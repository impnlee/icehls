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
