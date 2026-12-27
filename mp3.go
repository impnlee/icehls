package main

// parseMP3Header parses an MPEG audio (Layer III) frame header.
// It returns the full frame length (header + payload) and frame properties.
func parseMP3Header(h []byte) (frameLen, samples, sampleRate, bitrate, channels int, ok bool) {
	if len(h) < 4 || h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
		return
	}
	version := (h[1] >> 3) & 0x03 // 0 = MPEG 2.5, 2 = MPEG 2, 3 = MPEG 1
	layer := (h[1] >> 1) & 0x03   // 1 = Layer III
	if version == 1 || layer != 1 {
		return
	}
	brIdx := int(h[2] >> 4)
	srIdx := int((h[2] >> 2) & 0x03)
	padding := int((h[2] >> 1) & 0x01)
	if brIdx == 0 || brIdx == 15 || srIdx == 3 {
		return
	}

	var kbps int
	switch brIdx {
	case 1:
		kbps = 32
	case 2:
		kbps = 40
	case 3:
		kbps = 48
	case 4:
		kbps = 56
	case 5:
		kbps = 64
	case 6:
		kbps = 80
	case 7:
		kbps = 96
	case 8:
		kbps = 112
	case 9:
		kbps = 128
	case 10:
		kbps = 160
	case 11:
		kbps = 192
	case 12:
		kbps = 224
	case 13:
		kbps = 256
	case 14:
		kbps = 320
	}
	var rates [3]int
	if version == 3 {
		rates = [3]int{44100, 48000, 32000}
	} else {
		// MPEG 2 and MPEG 2.5 Layer III bitrate table
		switch brIdx {
		case 1:
			kbps = 8
		case 2:
			kbps = 16
		case 3:
			kbps = 24
		case 4:
			kbps = 32
		case 5:
			kbps = 40
		case 6:
			kbps = 48
		case 7:
			kbps = 56
		case 8:
			kbps = 64
		case 9:
			kbps = 80
		case 10:
			kbps = 96
		case 11:
			kbps = 112
		case 12:
			kbps = 128
		case 13:
			kbps = 144
		case 14:
			kbps = 160
		}
		if version == 2 {
			rates = [3]int{22050, 24000, 16000}
		} else {
			rates = [3]int{11025, 12000, 8000}
		}
	}
	sampleRate = rates[srIdx]
	bitrate = kbps * 1000
	if version == 3 {
		frameLen = 144*kbps*1000/sampleRate + padding
		samples = 1152
	} else {
		frameLen = 72*kbps*1000/sampleRate + padding
		samples = 576
	}
	channels = 2
	if h[3]>>6 == 3 {
		channels = 1
	}
	ok = frameLen >= 4
	return
}
