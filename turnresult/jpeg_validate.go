package turnresult

import (
	"encoding/binary"
)

type jpegHuff struct {
	defined bool
	minCode [17]int
	maxCode [17]int
	valPtr  [17]int
	values  [256]byte
}

func (h *jpegHuff) parse(data []byte) (int, bool) {
	if len(data) < 16 {
		return 0, false
	}
	var counts [16]int
	total := 0
	for i := 0; i < 16; i++ {
		counts[i] = int(data[i])
		total += counts[i]
	}
	if total > 256 || len(data) < 16+total {
		return 0, false
	}
	code := 0
	idx := 0
	for l := 1; l <= 16; l++ {
		c := counts[l-1]
		if c == 0 {
			h.maxCode[l] = -1
		} else {
			h.minCode[l] = code
			h.valPtr[l] = idx
			code += c
			h.maxCode[l] = code - 1
			idx += c
		}
		if code > (1 << l) {
			return 0, false
		}
		code <<= 1
	}
	copy(h.values[:total], data[16:16+total])
	h.defined = true
	return 16 + total, true
}

type jpegBitReader struct {
	data  []byte
	pos   int
	bits  uint32
	nBits int
}

func (r *jpegBitReader) readByteStuffed() (byte, bool) {
	if r.pos >= len(r.data) {
		return 0, false
	}
	b := r.data[r.pos]
	r.pos++
	if b != 0xff {
		return b, true
	}
	if r.pos >= len(r.data) {
		return 0, false
	}
	if r.data[r.pos] == 0x00 {
		r.pos++
		return 0xff, true
	}
	// Hit an unstuffed marker inside entropy-coded data (for example a
	// premature EOI or misplaced restart marker).
	r.pos--
	return 0, false
}

func (r *jpegBitReader) readBit() (int, bool) {
	if r.nBits == 0 {
		b, ok := r.readByteStuffed()
		if !ok {
			return 0, false
		}
		r.bits = uint32(b)
		r.nBits = 8
	}
	r.nBits--
	return int((r.bits >> r.nBits) & 1), true
}

func (r *jpegBitReader) readBits(n int) (int, bool) {
	if n == 0 {
		return 0, true
	}
	val := 0
	for n > 0 {
		if r.nBits == 0 {
			b, ok := r.readByteStuffed()
			if !ok {
				return 0, false
			}
			r.bits = uint32(b)
			r.nBits = 8
		}
		take := n
		if take > r.nBits {
			take = r.nBits
		}
		r.nBits -= take
		val = (val << take) | int((r.bits>>r.nBits)&((1<<take)-1))
		n -= take
	}
	return val, true
}

func (r *jpegBitReader) decode(h *jpegHuff) (byte, bool) {
	if !h.defined {
		return 0, false
	}
	code := 0
	for l := 1; l <= 16; l++ {
		bit, ok := r.readBit()
		if !ok {
			return 0, false
		}
		code = (code << 1) | bit
		if h.maxCode[l] >= 0 && code <= h.maxCode[l] {
			return h.values[h.valPtr[l]+(code-h.minCode[l])], true
		}
	}
	return 0, false
}

func (r *jpegBitReader) expectRestart(expected byte) bool {
	r.nBits = 0
	if r.pos >= len(r.data) || r.data[r.pos] != 0xff {
		return false
	}
	for r.pos < len(r.data) && r.data[r.pos] == 0xff {
		r.pos++
	}
	if r.pos >= len(r.data) || r.data[r.pos] != expected {
		return false
	}
	r.pos++
	return true
}

func (r *jpegBitReader) finishScan() bool {
	r.nBits = 0
	if r.pos >= len(r.data) || r.data[r.pos] != 0xff {
		return false
	}
	return true
}

type jpegComp struct {
	id   byte
	h, v int
	tq   byte
}

// validateJPEGBitstream parses JPEG markers and decodes Huffman-coded entropy
// scans (including progressive scans, multi-scan sequential scans with restart
// markers, SOF3 lossless scans, and non-standard chroma subsampling ratios that
// Go's stdlib image/jpeg rejects), ensuring every scan decodes its exact
// expected MCU count without premature truncation.
func validateJPEGBitstream(data []byte) (valid bool, width, height int, skipStdlibDecode bool) {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return false, 0, 0, false
	}
	var (
		dcHuff            [4]jpegHuff
		acHuff            [4]jpegHuff
		comps             []jpegComp
		maxH, maxV        int
		precision         int
		ri                int
		sawSOF            bool
		sawSOS            bool
		isProgressive     bool
		isLossless        bool
		isArithmetic      bool
		hasRestart        bool
		hasNonInterleaved bool
		sawDC             [4]bool
		nonzero           [4][]uint64
	)

	i := 2
	for i < len(data) {
		if data[i] != 0xff {
			return false, 0, 0, false
		}
		for i < len(data) && data[i] == 0xff {
			i++
		}
		if i >= len(data) {
			return false, 0, 0, false
		}
		marker := data[i]
		i++
		if marker == 0xd9 { // EOI
			if !sawSOF || !sawSOS {
				return false, 0, 0, false
			}
			if isProgressive && !isArithmetic {
				for c := range comps {
					if !sawDC[c] {
						return false, 0, 0, false
					}
				}
			}
			skip := isLossless || isArithmetic || ((isProgressive || hasNonInterleaved) && hasRestart)
			return true, width, height, skip
		}
		if marker == 0x00 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd8) {
			if marker >= 0xd0 && marker <= 0xd7 {
				hasRestart = true
			}
			continue
		}
		if i+2 > len(data) {
			return false, 0, 0, false
		}
		segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
		if segLen < 2 || i+segLen > len(data) {
			return false, 0, 0, false
		}
		seg := data[i+2 : i+segLen]
		i += segLen

		switch marker {
		case 0xc0, 0xc1, 0xc2, 0xc3, 0xc5, 0xc6, 0xc7, 0xc9, 0xca, 0xcb, 0xcd, 0xce, 0xcf:
			if sawSOF || len(seg) < 6 {
				return false, 0, 0, false
			}
			isLossless = marker == 0xc3 || marker == 0xc7 || marker == 0xcb || marker == 0xcf
			isProgressive = marker == 0xc2 || marker == 0xca
			isArithmetic = marker == 0xc9 || marker == 0xca || marker == 0xcb || marker == 0xcd || marker == 0xce || marker == 0xcf
			precision = int(seg[0])
			if isLossless {
				if precision < 2 || precision > 16 {
					return false, 0, 0, false
				}
			} else if precision != 8 && precision != 12 {
				return false, 0, 0, false
			}
			height = int(binary.BigEndian.Uint16(seg[1:3]))
			width = int(binary.BigEndian.Uint16(seg[3:5]))
			nComp := int(seg[5])
			if width < 1 || height < 1 || nComp < 1 || nComp > 4 || len(seg) != 6+3*nComp {
				return false, 0, 0, false
			}
			comps = make([]jpegComp, nComp)
			maxH, maxV = 0, 0
			for c := 0; c < nComp; c++ {
				id := seg[6+3*c]
				sf := seg[6+3*c+1]
				tq := seg[6+3*c+2]
				hs, vs := int(sf>>4), int(sf&0x0f)
				if hs < 1 || hs > 4 || vs < 1 || vs > 4 {
					return false, 0, 0, false
				}
				if isLossless {
					if tq != 0 {
						return false, 0, 0, false
					}
				} else if tq > 3 {
					return false, 0, 0, false
				}
				comps[c] = jpegComp{id: id, h: hs, v: vs, tq: tq}
				if hs > maxH {
					maxH = hs
				}
				if vs > maxV {
					maxV = vs
				}
			}
			sawSOF = true

		case 0xc4: // DHT
			pos := 0
			for pos < len(seg) {
				tc := seg[pos] >> 4
				th := seg[pos] & 0x0f
				pos++
				if tc > 1 || th > 3 {
					return false, 0, 0, false
				}
				var n int
				var ok bool
				if tc == 0 {
					n, ok = dcHuff[th].parse(seg[pos:])
				} else {
					n, ok = acHuff[th].parse(seg[pos:])
				}
				if !ok {
					return false, 0, 0, false
				}
				pos += n
			}

		case 0xdd: // DRI
			if len(seg) != 2 {
				return false, 0, 0, false
			}
			ri = int(binary.BigEndian.Uint16(seg[0:2]))
			if ri > 0 {
				hasRestart = true
			}

		case 0xda: // SOS
			if !sawSOF || len(seg) < 6 {
				return false, 0, 0, false
			}
			nComp := int(seg[0])
			if nComp < 1 || nComp > len(comps) || len(seg) != 4+2*nComp {
				return false, 0, 0, false
			}
			if nComp < len(comps) {
				hasNonInterleaved = true
			}
			type scanSpec struct {
				compIdx int
				td, ta  int
			}
			specs := make([]scanSpec, nComp)
			seenComp := [4]bool{}
			for c := 0; c < nComp; c++ {
				cs := seg[1+2*c]
				td := int(seg[2+2*c] >> 4)
				ta := int(seg[2+2*c] & 0x0f)
				if td > 3 || ta > 3 {
					return false, 0, 0, false
				}
				compIdx := -1
				for j, comp := range comps {
					if comp.id == cs {
						compIdx = j
						break
					}
				}
				if compIdx < 0 || seenComp[compIdx] {
					return false, 0, 0, false
				}
				seenComp[compIdx] = true
				specs[c] = scanSpec{compIdx: compIdx, td: td, ta: ta}
			}
			ss := int(seg[1+2*nComp])
			se := int(seg[2+2*nComp])
			ah := int(seg[3+2*nComp] >> 4)
			al := int(seg[3+2*nComp] & 0x0f)

			if isLossless {
				if ss < 1 || ss > 7 || se != 0 || ah != 0 || al >= precision {
					return false, 0, 0, false
				}
			} else if isProgressive {
				if ss > se || se > 63 || ah > 13 || al > 13 {
					return false, 0, 0, false
				}
				if ss == 0 && se != 0 {
					return false, 0, 0, false
				}
				if ss > 0 && nComp != 1 {
					return false, 0, 0, false
				}
				if ah != 0 && ah != al+1 {
					return false, 0, 0, false
				}
				if ss == 0 {
					for _, sp := range specs {
						sawDC[sp.compIdx] = true
					}
				}
			} else if ss != 0 || se != 63 || ah != 0 || al != 0 {
				return false, 0, 0, false
			}

			if !isArithmetic {
				for _, sp := range specs {
					if isLossless {
						if !dcHuff[sp.td].defined {
							return false, 0, 0, false
						}
					} else if !isProgressive {
						if !dcHuff[sp.td].defined || !acHuff[sp.ta].defined {
							return false, 0, 0, false
						}
					} else if ss == 0 {
						if ah == 0 && !dcHuff[sp.td].defined {
							return false, 0, 0, false
						}
					} else if !acHuff[sp.ta].defined {
						return false, 0, 0, false
					}
				}
			}

			if isArithmetic || int64(width)*int64(height) > maxDecodePixels {
				// Skip arithmetic scans or images above decode budget by
				// scanning to the next non-stuffed/non-RST marker.
				scanStart := i
				found := false
				for i < len(data) {
					if data[i] != 0xff {
						i++
						continue
					}
					j := i + 1
					for j < len(data) && data[j] == 0xff {
						j++
					}
					if j >= len(data) {
						return false, 0, 0, false
					}
					next := data[j]
					if next == 0x00 || (next >= 0xd0 && next <= 0xd7) {
						if next >= 0xd0 && next <= 0xd7 {
							hasRestart = true
						}
						i = j + 1
						continue
					}
					i = j - 1
					found = true
					break
				}
				if !found || (!isArithmetic && i == scanStart) {
					return false, 0, 0, false
				}
				sawSOS = true
				continue
			}

			maxDCBits := 11
			if precision > 8 {
				maxDCBits = 15
			}
			br := jpegBitReader{data: data, pos: i}
			expectedRST := byte(0xd0)
			eobRun := 0

			if isLossless {
				var totalMCUs int
				if nComp == 1 {
					comp := comps[specs[0].compIdx]
					compW := (width*comp.h + maxH - 1) / maxH
					compH := (height*comp.v + maxV - 1) / maxV
					totalMCUs = compW * compH
				} else {
					mxx := (width + maxH - 1) / maxH
					myy := (height + maxV - 1) / maxV
					totalMCUs = mxx * myy
				}
				if totalMCUs < 1 {
					return false, 0, 0, false
				}
				for mcu := 0; mcu < totalMCUs; mcu++ {
					if nComp == 1 {
						if !decodeLosslessSample(&br, &dcHuff[specs[0].td]) {
							return false, 0, 0, false
						}
					} else {
						for _, sp := range specs {
							comp := comps[sp.compIdx]
							samplesInMCU := comp.h * comp.v
							for s := 0; s < samplesInMCU; s++ {
								if !decodeLosslessSample(&br, &dcHuff[sp.td]) {
									return false, 0, 0, false
								}
							}
						}
					}
					if ri > 0 && (mcu+1)%ri == 0 && mcu+1 < totalMCUs {
						if !br.expectRestart(expectedRST) {
							return false, 0, 0, false
						}
						expectedRST = 0xd0 + ((expectedRST - 0xd0 + 1) & 7)
					}
				}
				if !br.finishScan() {
					return false, 0, 0, false
				}
				i = br.pos
				sawSOS = true
				continue
			}

			if nComp == 1 {
				sp := specs[0]
				comp := comps[sp.compIdx]
				compW := (width*comp.h + maxH - 1) / maxH
				compH := (height*comp.v + maxV - 1) / maxV
				bx := (compW + 7) / 8
				by := (compH + 7) / 8
				totalBlocks := bx * by
				if totalBlocks < 1 {
					return false, 0, 0, false
				}
				if isProgressive && ss > 0 && nonzero[sp.compIdx] == nil {
					nonzero[sp.compIdx] = make([]uint64, totalBlocks)
				}
				for bIdx := 0; bIdx < totalBlocks; bIdx++ {
					if !isProgressive {
						if !decodeSequentialBlock(&br, &dcHuff[sp.td], &acHuff[sp.ta], maxDCBits) {
							return false, 0, 0, false
						}
					} else if ss == 0 {
						if !decodeProgressiveDC(&br, &dcHuff[sp.td], ah, maxDCBits) {
							return false, 0, 0, false
						}
					} else if ah == 0 {
						if !decodeProgressiveACFirst(&br, &acHuff[sp.ta], ss, se, &eobRun, &nonzero[sp.compIdx][bIdx]) {
							return false, 0, 0, false
						}
					} else {
						if !decodeProgressiveACRefine(&br, &acHuff[sp.ta], ss, se, &eobRun, &nonzero[sp.compIdx][bIdx]) {
							return false, 0, 0, false
						}
					}
					if ri > 0 && (bIdx+1)%ri == 0 && bIdx+1 < totalBlocks {
						if !br.expectRestart(expectedRST) {
							return false, 0, 0, false
						}
						expectedRST = 0xd0 + ((expectedRST - 0xd0 + 1) & 7)
						eobRun = 0
					}
				}
			} else {
				mxx := (width + 8*maxH - 1) / (8 * maxH)
				myy := (height + 8*maxV - 1) / (8 * maxV)
				totalMCUs := mxx * myy
				if totalMCUs < 1 {
					return false, 0, 0, false
				}
				for mcu := 0; mcu < totalMCUs; mcu++ {
					for _, sp := range specs {
						comp := comps[sp.compIdx]
						blocksInMCU := comp.h * comp.v
						for b := 0; b < blocksInMCU; b++ {
							if !isProgressive {
								if !decodeSequentialBlock(&br, &dcHuff[sp.td], &acHuff[sp.ta], maxDCBits) {
									return false, 0, 0, false
								}
							} else {
								if !decodeProgressiveDC(&br, &dcHuff[sp.td], ah, maxDCBits) {
									return false, 0, 0, false
								}
							}
						}
					}
					if ri > 0 && (mcu+1)%ri == 0 && mcu+1 < totalMCUs {
						if !br.expectRestart(expectedRST) {
							return false, 0, 0, false
						}
						expectedRST = 0xd0 + ((expectedRST - 0xd0 + 1) & 7)
						eobRun = 0
					}
				}
			}
			if eobRun != 0 || !br.finishScan() {
				return false, 0, 0, false
			}
			i = br.pos
			sawSOS = true
		}
	}
	return false, 0, 0, false
}

func decodeLosslessSample(br *jpegBitReader, dcH *jpegHuff) bool {
	s, ok := br.decode(dcH)
	if !ok || s > 16 {
		return false
	}
	if s == 16 {
		// ITU-T T.81 Table H.1: category 16 encodes -32768 with 0 additional bits.
		return true
	}
	_, ok = br.readBits(int(s))
	return ok
}

func decodeSequentialBlock(br *jpegBitReader, dcH, acH *jpegHuff, maxDCBits int) bool {
	s, ok := br.decode(dcH)
	if !ok || int(s) > maxDCBits {
		return false
	}
	if _, ok := br.readBits(int(s)); !ok {
		return false
	}
	for k := 1; k < 64; {
		sym, ok := br.decode(acH)
		if !ok {
			return false
		}
		r := int(sym >> 4)
		sz := int(sym & 0x0f)
		if sz == 0 {
			if r == 0 {
				break
			}
			if r == 15 {
				k += 16
				if k > 64 {
					return false
				}
				continue
			}
			return false
		}
		k += r
		if k >= 64 {
			return false
		}
		if _, ok := br.readBits(sz); !ok {
			return false
		}
		k++
	}
	return true
}

func decodeProgressiveDC(br *jpegBitReader, dcH *jpegHuff, ah, maxDCBits int) bool {
	if ah == 0 {
		s, ok := br.decode(dcH)
		if !ok || int(s) > maxDCBits {
			return false
		}
		_, ok = br.readBits(int(s))
		return ok
	}
	_, ok := br.readBit()
	return ok
}

func decodeProgressiveACFirst(br *jpegBitReader, acH *jpegHuff, ss, se int, eobRun *int, mask *uint64) bool {
	if *eobRun > 0 {
		*eobRun--
		return true
	}
	for k := ss; k <= se; {
		sym, ok := br.decode(acH)
		if !ok {
			return false
		}
		r := int(sym >> 4)
		sz := int(sym & 0x0f)
		if sz == 0 {
			if r == 15 {
				k += 16
				if k > se+1 {
					return false
				}
				continue
			}
			run := 1 << r
			if r > 0 {
				extra, ok := br.readBits(r)
				if !ok {
					return false
				}
				run += extra
			}
			*eobRun = run - 1
			return true
		}
		k += r
		if k > se {
			return false
		}
		if _, ok := br.readBits(sz); !ok {
			return false
		}
		*mask |= uint64(1) << k
		k++
	}
	return true
}

func decodeProgressiveACRefine(br *jpegBitReader, acH *jpegHuff, ss, se int, eobRun *int, mask *uint64) bool {
	k := ss
	if *eobRun == 0 {
		for k <= se {
			sym, ok := br.decode(acH)
			if !ok {
				return false
			}
			r := int(sym >> 4)
			sz := int(sym & 0x0f)
			if sz == 0 {
				if r != 15 {
					run := 1 << r
					if r > 0 {
						extra, ok := br.readBits(r)
						if !ok {
							return false
						}
						run += extra
					}
					*eobRun = run
					break
				}
				// ZRL in AC refine skips 16 zero coefficients while refining
				// any already-nonzero coefficients along the way.
				zeros := 16
				for k <= se {
					if (*mask & (uint64(1) << k)) != 0 {
						if _, ok := br.readBit(); !ok {
							return false
						}
					} else {
						zeros--
						if zeros == 0 {
							k++
							break
						}
					}
					k++
				}
				if zeros > 0 {
					return false
				}
				continue
			}
			if sz != 1 {
				return false
			}
			if _, ok := br.readBit(); !ok {
				return false
			}
			placed := false
			for k <= se {
				if (*mask & (uint64(1) << k)) != 0 {
					if _, ok := br.readBit(); !ok {
						return false
					}
				} else {
					if r == 0 {
						*mask |= uint64(1) << k
						placed = true
						k++
						break
					}
					r--
				}
				k++
			}
			if !placed {
				return false
			}
		}
	}
	if *eobRun > 0 {
		for ; k <= se; k++ {
			if (*mask & (uint64(1) << k)) != 0 {
				if _, ok := br.readBit(); !ok {
					return false
				}
			}
		}
		*eobRun--
	}
	return true
}
