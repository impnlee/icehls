package main

// Minimal MPEG-TS muxer for audio-only HLS (MP3 or ADTS AAC).
// Every segment starts with a PAT and a PMT, followed by PES packets that
// carry one audio frame each.
//
// One TSMuxer belongs to one source and is used from one goroutine only
// (under the mount lock). It keeps its buffers, so steady-state muxing does
// not allocate memory per packet.

const (
	pidPAT   = 0x0000
	pidPMT   = 0x1000
	pidAudio = 0x0101

	tsPacketSize = 188
	tsHeaderSize = 4

	streamTypeMP3 = 0x03
	streamTypeAAC = 0x0F
)

type TSMuxer struct {
	streamType byte
	ccPAT      byte
	ccPMT      byte
	ccAudio    byte

	patPkt [tsPacketSize]byte
	pmtPkt [tsPacketSize]byte

	pes []byte
	pkt [tsPacketSize]byte
}

func NewTSMuxer(streamType byte) *TSMuxer {
	m := &TSMuxer{streamType: streamType}
	m.buildPSI()
	return m
}

var mpegCRC32Table [256]uint32

func init() {
	for i := 0; i < 256; i++ {
		c := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if c&0x80000000 != 0 {
				c = (c << 1) ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		mpegCRC32Table[i] = c
	}
}

func mpegCRC32(data []byte) uint32 {
	c := uint32(0xFFFFFFFF)
	for _, b := range data {
		c = (c << 8) ^ mpegCRC32Table[byte(c>>24)^b]
	}
	return c
}

func appendCRC(section []byte) []byte {
	crc := mpegCRC32(section)
	return append(section, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
}

// fillPSIPacket writes one PSI section into a 188-byte TS packet.
// The continuity counter in byte 3 is set later by Tables.
func fillPSIPacket(pkt []byte, pid uint16, section []byte) {
	pkt[0] = 0x47
	pkt[1] = byte(pid>>8) | 0x40 // payload_unit_start_indicator
	pkt[2] = byte(pid)
	pkt[3] = 0x10 // payload only
	pkt[4] = 0x00 // pointer_field
	n := copy(pkt[5:], section)
	for i := 5 + n; i < tsPacketSize; i++ {
		pkt[i] = 0xFF
	}
}

// buildPSI builds the PAT and PMT packets once, including their CRC.
func (m *TSMuxer) buildPSI() {
	pat := []byte{
		0x00,       // table_id: program association
		0xB0, 0x0D, // section_length = 13
		0x00, 0x01, // transport_stream_id
		0xC1,       // version 0, current_next 1
		0x00, 0x00, // section_number, last_section_number
		0x00, 0x01, // program_number 1
		0xE0 | byte(pidPMT>>8), byte(pidPMT & 0xFF),
	}
	pat = appendCRC(pat)

	pmt := []byte{
		0x02,       // table_id: program map
		0xB0, 0x12, // section_length = 18
		0x00, 0x01, // program_number
		0xC1,       // version 0, current_next 1
		0x00, 0x00, // section_number, last_section_number
		0xE0 | byte(pidAudio>>8), byte(pidAudio & 0xFF), // PCR_PID
		0xF0, 0x00, // program_info_length = 0
		m.streamType,
		0xE0 | byte(pidAudio>>8), byte(pidAudio & 0xFF), // elementary_PID
		0xF0, 0x00, // ES_info_length = 0
	}
	pmt = appendCRC(pmt)

	fillPSIPacket(m.patPkt[:], pidPAT, pat)
	fillPSIPacket(m.pmtPkt[:], pidPMT, pmt)
}

// AppendTables appends the PAT and PMT packets for the start of a new
// segment to dst. It does not allocate.
func (m *TSMuxer) AppendTables(dst []byte) []byte {
	start := len(dst)
	dst = append(dst, m.patPkt[:]...)
	dst = append(dst, m.pmtPkt[:]...)
	dst[start+3] = 0x10 | (m.ccPAT & 0x0F)
	dst[start+tsPacketSize+3] = 0x10 | (m.ccPMT & 0x0F)
	m.ccPAT = (m.ccPAT + 1) & 0x0F
	m.ccPMT = (m.ccPMT + 1) & 0x0F
	return dst
}

func encodePTS(pts int64) [5]byte {
	v := uint64(pts) & 0x1FFFFFFFF
	return [5]byte{
		byte((v>>30)&0x07)<<1 | 0x01,
		byte(v >> 22),
		byte((v>>15)&0x7F)<<1 | 0x01,
		byte(v >> 7),
		byte(v&0x7F)<<1 | 0x01,
	}
}

// Frame appends one audio frame as a PES packet (with PTS and PCR) to out.
func (m *TSMuxer) Frame(out []byte, pts int64, payload []byte) []byte {
	pesLen := 3 + 5 + len(payload)
	if pesLen > 0xFFFF {
		pesLen = 0xFFFF
	}
	buf := m.pes[:0]
	buf = append(buf, 0x00, 0x00, 0x01, 0xC0) // start code, stream_id: audio
	buf = append(buf, byte(pesLen>>8), byte(pesLen))
	buf = append(buf, 0x80, 0x80, 0x05) // marker bits, PTS only, header data length 5
	p := encodePTS(pts)
	buf = append(buf, p[:]...)
	buf = append(buf, payload...)
	pes := buf

	// PCR is based on the same 90 kHz clock as PTS.
	pcr := (uint64(pts&((1<<33)-1)) << 15) | 0x7E00

	first := true
	for len(pes) > 0 {
		pkt := m.pkt[:]
		clear(pkt)
		pkt[0] = 0x47
		pkt[1] = byte(pidAudio >> 8)
		if first {
			pkt[1] |= 0x40 // payload_unit_start_indicator
		}
		pkt[2] = byte(pidAudio & 0xFF)
		cc := m.ccAudio & 0x0F
		m.ccAudio = (m.ccAudio + 1) & 0x0F

		if first {
			// adaptation field: length 7, flags 0x10 (PCR), 6 bytes PCR
			const afLen = 8 // length byte + 7 content bytes
			const maxPayload = 184 - afLen
			if len(pes) >= maxPayload {
				pkt[3] = 0x30 | cc // adaptation field + payload
				pkt[4] = 7
				pkt[5] = 0x10
				pkt[6] = byte(pcr >> 40)
				pkt[7] = byte(pcr >> 32)
				pkt[8] = byte(pcr >> 24)
				pkt[9] = byte(pcr >> 16)
				pkt[10] = byte(pcr >> 8)
				pkt[11] = byte(pcr)
				copy(pkt[12:], pes[:maxPayload])
				pes = pes[maxPayload:]
			} else {
				stuffTotal := 184 - len(pes) // bytes from pkt[4] up to the payload
				afl := stuffTotal - 1        // adaptation_field_length
				pkt[3] = 0x30 | cc
				pkt[4] = byte(afl)
				if afl >= 7 {
					pkt[5] = 0x10
					pkt[6] = byte(pcr >> 40)
					pkt[7] = byte(pcr >> 32)
					pkt[8] = byte(pcr >> 24)
					pkt[9] = byte(pcr >> 16)
					pkt[10] = byte(pcr >> 8)
					pkt[11] = byte(pcr)
					for i := 12; i < tsHeaderSize+stuffTotal; i++ {
						pkt[i] = 0xFF
					}
				} else if afl >= 1 {
					// Frame too small for a PCR field: flags + stuffing only.
					pkt[5] = 0x00
					for i := 6; i < tsHeaderSize+stuffTotal; i++ {
						pkt[i] = 0xFF
					}
				}
				copy(pkt[tsHeaderSize+stuffTotal:], pes)
				pes = nil
			}
			first = false
		} else if len(pes) >= 184 {
			pkt[3] = 0x10 | cc // payload only
			copy(pkt[tsHeaderSize:], pes[:184])
			pes = pes[184:]
		} else {
			stuffTotal := 184 - len(pes)
			afl := stuffTotal - 1
			pkt[3] = 0x30 | cc
			pkt[4] = byte(afl)
			if afl >= 1 {
				pkt[5] = 0x00
				for i := 6; i < tsHeaderSize+stuffTotal; i++ {
					pkt[i] = 0xFF
				}
			}
			copy(pkt[tsHeaderSize+stuffTotal:], pes)
			pes = nil
		}
		out = append(out, pkt...)
	}
	m.pes = buf[:0]
	return out
}
