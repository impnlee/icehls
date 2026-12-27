package main

var adtsSampleRates = [16]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350, 0, 0, 0}

// adtsProfiles maps the 2-bit ADTS profile field to a name.
// The field value is the AAC audio object type minus one.
var adtsProfiles = [4]string{"Main", "LC", "SSR", "LTP"}

// parseADTSHeader parses an ADTS AAC frame header.
// It returns the full frame length (header + payload), the frame properties
// and the AAC profile name (Main, LC, SSR or LTP).
func parseADTSHeader(h []byte) (frameLen, samples, sampleRate, bitrate, channels int, profile string, ok bool) {
	if len(h) < 7 || h[0] != 0xFF || h[1]&0xF6 != 0xF0 {
		return
	}
	srIdx := int((h[2] >> 2) & 0x0F)
	if srIdx > 12 {
		return
	}
	sampleRate = adtsSampleRates[srIdx]
	if sampleRate == 0 {
		return
	}
	profile = adtsProfiles[(h[2]>>6)&0x03]
	chCfg := int(h[2]&0x01)<<2 | int(h[3]>>6)
	channels = chCfg
	if chCfg == 7 {
		channels = 8
	}
	hdrLen := 7
	if h[1]&0x01 == 0 {
		hdrLen = 9 // CRC present
	}
	frameLen = int(h[3]&0x03)<<11 | int(h[4])<<3 | int(h[5]>>5)
	rawBlocks := int(h[6] & 0x03)
	if frameLen < hdrLen {
		return
	}
	samples = 1024 * (rawBlocks + 1)
	bitrate = frameLen * 8 * sampleRate / samples
	ok = true
	return
}

// HE-AAC (SBR) has no flag in the ADTS header. In the common mono and stereo
// case, each raw data block ends with a fill element that carries SBR data,
// then the end element (111), then up to 7 padding bits. These helpers read
// that end of the frame, so no decoding is needed.

const (
	sbrProbeFrames = 16 // frames to look at before the profile is fixed
	sbrMinFrames   = 8  // fewer frames than this do not decide
)

func bitsAt(raw []byte, at, n int) (int, bool) {
	if at < 0 || n < 0 || n > 8 || at+n > len(raw)*8 {
		return 0, false
	}
	v := 0
	for i := 0; i < n; i++ {
		pos := at + i
		v = v<<1 | int((raw[pos/8]>>(7-uint(pos%8)))&1)
	}
	return v, true
}

type fillHit struct {
	start int
	kind  int // extension type at the start of the payload
}

// fillsEndingAt returns the fill elements whose payload ends exactly at bit stop.
func fillsEndingAt(raw []byte, stop int) []fillHit {
	var out []fillHit
	for count := 1; count < 270; count++ {
		escaped := count >= 15
		head := 7
		if escaped {
			head = 15
		}
		start := stop - (8*count + head)
		if start < 0 {
			break
		}
		if id, ok := bitsAt(raw, start, 3); !ok || id != 0b110 {
			continue
		}
		written, _ := bitsAt(raw, start+3, 4)
		matches := false
		if escaped {
			if written == 15 {
				if ext, ok := bitsAt(raw, start+7, 8); ok && 14+ext == count {
					matches = true
				}
			}
		} else {
			matches = written == count
		}
		if !matches {
			continue
		}
		if kind, ok := bitsAt(raw, start+head, 4); ok {
			out = append(out, fillHit{start: start, kind: kind})
		}
	}
	return out
}

// fillChainHasSBR reports whether a chain of up to 3 fill elements ending at
// bit stop holds SBR data (extension type 13) or SBR data with CRC (14).
func fillChainHasSBR(raw []byte, stop int) bool {
	for i := 0; i < 3; i++ {
		found := fillsEndingAt(raw, stop)
		for _, f := range found {
			if f.kind == 13 || f.kind == 14 {
				return true
			}
		}
		if len(found) != 1 {
			return false
		}
		stop = found[0].start
	}
	return false
}

// sbrAtEnd reports whether one raw AAC data block (an ADTS frame without its
// header) ends with SBR data and an end element.
func sbrAtEnd(raw []byte) bool {
	total := len(raw) * 8
	for pad := 0; pad < 8; pad++ {
		stop := total - pad - 3
		if stop < 0 {
			continue
		}
		if id, ok := bitsAt(raw, stop, 3); ok && id == 0b111 && fillChainHasSBR(raw, stop) {
			return true
		}
	}
	return false
}

// aacProfileTracker finds HE-AAC while the stream starts. ADTS headers of
// HE-AAC streams show the core profile (usually LC) and no SBR flag.
//
// The stream counts as HE-AAC when at least half of its first frames end with
// SBR data. Mono and stereo frames only: in multichannel frames another
// channel's element can come last.
type aacProfileTracker struct {
	frames  int
	hits    int
	decided bool
	he      bool
}

// feed returns the profile to report for one frame. payload is the ADTS
// frame without its header. changed is true when the profile just changed.
func (t *aacProfileTracker) feed(headerProfile string, channels int, payload []byte) (profile string, changed bool) {
	if t.decided {
		if t.he {
			return "HE-AAC", false
		}
		return headerProfile, false
	}
	if channels != 1 && channels != 2 {
		t.decided = true
		return headerProfile, false
	}
	t.frames++
	if sbrAtEnd(payload) {
		t.hits++
	}
	if t.frames >= sbrMinFrames && 2*t.hits >= t.frames {
		t.decided = true
		t.he = true
		return "HE-AAC", true
	}
	if t.frames >= sbrProbeFrames {
		t.decided = true
	}
	return headerProfile, false
}

// detectCodec returns "mp3", "aac" or "" when the buffer does not start
// with a valid frame header of either format.
func detectCodec(buf []byte) string {
	if len(buf) >= 7 {
		if _, _, _, _, _, _, ok := parseADTSHeader(buf); ok {
			return "aac"
		}
	}
	if len(buf) >= 4 {
		if _, _, _, _, _, ok := parseMP3Header(buf); ok {
			return "mp3"
		}
	}
	return ""
}
