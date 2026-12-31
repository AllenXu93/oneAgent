//go:build darwin || linux

package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"errors"
	"io"
	"os"

	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/store/local"
)

const nativeBoundary = 4 << 10

type nativeIdentity struct {
	Device uint64
	Inode  uint64
	Change int64
}

type nativeStamp struct {
	Identity nativeIdentity
	Digest   []byte
	State    []byte
	Head     [sha256.Size]byte
	Tail     [sha256.Size]byte
}

// The fixed header makes the unchanged-file check independent of the digest
// state size. Go's SHA-256 marshaling stores the partial block for the next append.
const nativeStampHeader = 24

func nativeStampIdentity(data []byte) nativeIdentity {
	if len(data) < nativeStampHeader {
		return nativeIdentity{}
	}
	var identity nativeIdentity
	_, _ = binary.Decode(data, binary.LittleEndian, &identity)
	return identity
}

func decodeNativeStamp(data []byte) nativeStamp {
	stamp := nativeStamp{Identity: nativeStampIdentity(data)}
	if len(data) >= nativeStampHeader+3*sha256.Size {
		copy(stamp.Head[:], data[nativeStampHeader:])
		copy(stamp.Tail[:], data[nativeStampHeader+sha256.Size:])
		stamp.Digest = data[nativeStampHeader+2*sha256.Size : nativeStampHeader+3*sha256.Size]
		stamp.State = data[nativeStampHeader+3*sha256.Size:]
	}
	return stamp
}

func (stamp nativeStamp) encode() []byte {
	// A fixed-width struct of integer fields can always be encoded.
	data, _ := binary.Append(nil, binary.LittleEndian, stamp.Identity)
	if len(stamp.Digest) > 0 {
		data = append(data, stamp.Head[:]...)
		data = append(data, stamp.Tail[:]...)
		data = append(data, stamp.Digest...)
		data = append(data, stamp.State...)
	}
	return data
}

var errNativeChanged = errors.New("native file changed during collection")

func checkNativePath(source collect.Source, before os.FileInfo) error {
	after, err := os.Stat(source.Path)
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) || after.Size() < before.Size() ||
		(after.Size() == before.Size() && nativeFileIdentity(before) != nativeFileIdentity(after)) {
		return errNativeChanged
	}
	return nil
}

func nativeContinues(source collect.Source, info os.FileInfo, identity nativeIdentity, have local.Progress, stamp nativeStamp) (bool, error) {
	if have.Offset == 0 {
		return true, nil
	}
	if !source.Compressed && info.Size() < have.Offset {
		return false, nil
	}
	// Older databases have offsets but no evidence about their bytes. Backfill
	// on the first sweep, preserving a legacy file whose same path still fits.
	if len(stamp.Digest) == 0 {
		return source.Path == have.Path, nil
	}
	if !source.Compressed && source.Path == have.Path && info.Size() > have.Size &&
		stamp.Identity.Device == identity.Device && stamp.Identity.Inode == identity.Inode {
		head, tail, err := nativeBoundaries(source, info, have.Offset)
		return stamp.Head == head && stamp.Tail == tail, err
	}
	digest, _, err := nativeDigest(source, info, have.Offset, 0, nil)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return false, nil
	}
	return bytes.Equal(digest, stamp.Digest), err
}

func checkpointNative(source collect.Source, info os.FileInfo, identity nativeIdentity, offset, previous int64, prior nativeStamp) ([]byte, nativeStamp, error) {
	stamp := nativeStamp{Identity: identity}
	if offset > 0 {
		if offset == previous && len(prior.Digest) > 0 {
			stamp.Digest, stamp.State, stamp.Head, stamp.Tail = prior.Digest, prior.State, prior.Head, prior.Tail
		} else {
			digest, state, err := nativeDigest(source, info, offset, previous, prior.State)
			if err != nil {
				return nil, stamp, err
			}
			stamp.Digest, stamp.State = digest, state
		}
		if !source.Compressed {
			var err error
			stamp.Head, stamp.Tail, err = nativeBoundaries(source, info, offset)
			if err != nil {
				return nil, stamp, err
			}
		}
	}
	if err := checkNativePath(source, info); err != nil {
		return nil, stamp, err
	}
	return stamp.encode(), stamp, nil
}

func nativeDigest(source collect.Source, info os.FileInfo, offset, start int64, state []byte) ([]byte, []byte, error) {
	hash := sha256.New()
	if start > 0 {
		if err := hash.(encoding.BinaryUnmarshaler).UnmarshalBinary(state); err != nil {
			hash.Reset()
			start = 0
		}
	}
	reader, err := collect.Open(source)
	if err != nil {
		return nil, nil, err
	}
	defer reader.Close()
	if file, ok := reader.(*os.File); ok {
		if err = verifyNativeDescriptor(file, info); err != nil {
			return nil, nil, err
		}
		if _, err = file.Seek(start, io.SeekStart); err != nil {
			return nil, nil, err
		}
	} else if _, err = io.CopyN(io.Discard, reader, start); err != nil {
		return nil, nil, err
	}
	if _, err = io.CopyN(hash, reader, offset-start); err != nil {
		return nil, nil, err
	}
	checkpoint, err := hash.(encoding.BinaryMarshaler).MarshalBinary()
	return hash.Sum(nil), checkpoint, err
}

func nativeBoundaries(source collect.Source, info os.FileInfo, offset int64) (head, tail [sha256.Size]byte, err error) {
	file, err := os.Open(source.Path)
	if err != nil {
		return head, tail, err
	}
	defer file.Close()
	if err = verifyNativeDescriptor(file, info); err != nil {
		return head, tail, err
	}
	sample := make([]byte, min(offset, nativeBoundary))
	if _, err = file.ReadAt(sample, 0); err != nil {
		return head, tail, err
	}
	head = sha256.Sum256(sample)
	if offset <= nativeBoundary {
		return head, head, nil
	}
	if _, err = file.ReadAt(sample, offset-int64(len(sample))); err != nil {
		return head, tail, err
	}
	return head, sha256.Sum256(sample), nil
}

func verifyNativeDescriptor(file *os.File, before os.FileInfo) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, info) {
		return errNativeChanged
	}
	return nil
}
