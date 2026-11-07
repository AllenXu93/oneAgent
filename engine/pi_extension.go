package engine

import (
	"bytes"
	_ "embed"
	"errors"
	"os"
	"strconv"
)

// piBashTimeoutExtension gives Pi's bash tool a default timeout when the model omits
// one. It is loaded with --extension and leaves Pi's tool itself in place.
//
//go:embed pi_bash_timeout.mjs
var piBashTimeoutExtension []byte

// preparePiBashTimeoutExtension writes the embedded extension to a private temporary
// file, with the host's timeout in seconds. The caller removes it when the turn ends.
func preparePiBashTimeoutExtension(seconds int) (string, error) {
	if seconds < 1 {
		seconds = 1
	}
	body := bytes.ReplaceAll(piBashTimeoutExtension, []byte("__SECONDS__"), []byte(strconv.Itoa(seconds)))
	f, err := os.CreateTemp("", "oneagent-pi-bash-timeout-*.mjs")
	if err != nil {
		return "", err
	}
	path := f.Name()
	_, writeErr := f.Write(body)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return "", errors.Join(writeErr, closeErr)
	}
	return path, nil
}
