package server

import (
	"encoding/binary"
	"errors"
)

const (
	cctvTSPacketSize = 188
	cctvVideoPID     = 0x100
)

type cctvDecryptStats struct {
	VideoNALs     int
	DecryptedNALs int
}

type cctvPacketSpan struct {
	packetOffset int
	payloadStart int
	payloadLen   int
}

func isMPEGTransportStream(data []byte) bool {
	if len(data) < cctvTSPacketSize || len(data)%cctvTSPacketSize != 0 {
		return false
	}
	for offset := 0; offset < len(data); offset += cctvTSPacketSize {
		if data[offset] != 0x47 {
			return false
		}
	}
	return true
}

// decryptCCTVTransportStream applies the classic hls_cdrm NAL transform used
// by the current CCTV live line. The TS packet count and packet size remain
// unchanged so Media3 can continue reading the live HLS playlist normally.
func decryptCCTVTransportStream(input []byte) ([]byte, cctvDecryptStats, error) {
	if !isMPEGTransportStream(input) {
		return nil, cctvDecryptStats{}, errors.New("invalid MPEG-TS segment")
	}
	data := append([]byte(nil), input...)
	stats := cctvDecryptStats{}
	pes := make([]byte, 0, 64<<10)
	spans := make([]cctvPacketSpan, 0, 256)
	shouldDecrypt := true
	flush := func() error {
		if len(spans) == 0 {
			pes = pes[:0]
			return nil
		}
		var err error
		pes, stats, err = decryptCCTVPES(data, pes, spans, shouldDecrypt, stats)
		if err != nil {
			return err
		}
		// The control marker, if present, affects only following NAL units in
		// this live segment. Current hls_cdrm chunks have no type-25 marker and
		// therefore use the classic layout from the first video NAL.
		shouldDecrypt = true
		pes = pes[:0]
		spans = spans[:0]
		return nil
	}

	for offset := 0; offset < len(data); offset += cctvTSPacketSize {
		packet := data[offset : offset+cctvTSPacketSize]
		pid := int(packet[1]&0x1f)<<8 | int(packet[2])
		if pid != cctvVideoPID {
			continue
		}
		adaptationControl := (packet[3] >> 4) & 0x03
		if adaptationControl == 0 {
			return nil, stats, errors.New("invalid transport packet adaptation field")
		}
		if adaptationControl == 2 {
			continue
		}
		payloadStart := 4
		if adaptationControl == 3 {
			payloadStart += 1 + int(packet[4])
		}
		if payloadStart > len(packet) {
			return nil, stats, errors.New("invalid transport packet payload offset")
		}
		if packet[1]&0x40 != 0 && len(spans) != 0 {
			if err := flush(); err != nil {
				return nil, stats, err
			}
		}
		payloadLen := len(packet) - payloadStart
		if payloadLen == 0 {
			continue
		}
		pes = append(pes, packet[payloadStart:]...)
		spans = append(spans, cctvPacketSpan{
			packetOffset: offset,
			payloadStart: payloadStart,
			payloadLen:   payloadLen,
		})
	}
	if err := flush(); err != nil {
		return nil, stats, err
	}
	return data, stats, nil
}

func decryptCCTVPES(data, pes []byte, spans []cctvPacketSpan, shouldDecrypt bool, stats cctvDecryptStats) ([]byte, cctvDecryptStats, error) {
	baseSkip := 0
	if len(pes) >= 9 && pes[0] == 0 && pes[1] == 0 && pes[2] == 1 {
		baseSkip = 9 + int(pes[8])
	}
	if baseSkip > len(pes) {
		return pes, stats, nil
	}
	header := append([]byte(nil), pes[:baseSkip]...)
	es := pes[baseSkip:]
	starts := cctvNALStartCodes(es)
	if len(starts) == 0 {
		return pes, stats, nil
	}
	newES := make([]byte, 0, len(es))
	cursor := 0
	for index, start := range starts {
		position, prefixLen := start[0], start[1]
		end := len(es)
		if index+1 < len(starts) {
			end = starts[index+1][0]
		}
		if cursor < position {
			newES = append(newES, es[cursor:position]...)
		}
		newES = append(newES, es[position:position+prefixLen]...)
		nalStart := position + prefixLen
		if nalStart < end {
			nal := append([]byte(nil), es[nalStart:end]...)
			var decrypted bool
			var err error
			nal, decrypted, err = decryptCCTVNAL(nal, &shouldDecrypt)
			if err != nil {
				return nil, stats, err
			}
			stats.VideoNALs++
			if decrypted {
				stats.DecryptedNALs++
			}
			newES = append(newES, nal...)
		}
		cursor = end
	}
	if cursor < len(es) {
		newES = append(newES, es[cursor:]...)
	}
	newPES := make([]byte, 0, len(header)+len(newES))
	newPES = append(newPES, header...)
	newPES = append(newPES, newES...)
	capacity := 0
	for _, span := range spans {
		capacity += span.payloadLen
	}
	if len(newPES) > capacity {
		return nil, stats, errors.New("CCTV PES grew while decrypting")
	}
	if capacity > len(newPES) {
		remaining := capacity - len(newPES)
		for index := len(spans) - 1; index >= 0 && remaining > 0; index-- {
			remaining -= growCCTVAdaptationField(data, spans[index].packetOffset, remaining)
		}
	}
	updatedSpans := make([]cctvPacketSpan, 0, len(spans))
	for _, span := range spans {
		packet := data[span.packetOffset : span.packetOffset+cctvTSPacketSize]
		adaptationControl := (packet[3] >> 4) & 0x03
		if adaptationControl == 0 || adaptationControl == 2 {
			continue
		}
		payloadStart := 4
		if adaptationControl == 3 {
			payloadStart += 1 + int(packet[4])
		}
		if payloadStart >= cctvTSPacketSize {
			continue
		}
		updatedSpans = append(updatedSpans, cctvPacketSpan{
			packetOffset: span.packetOffset,
			payloadStart: payloadStart,
			payloadLen:   cctvTSPacketSize - payloadStart,
		})
	}
	offset := 0
	for _, span := range updatedSpans {
		chunk := len(newPES) - offset
		if chunk < 0 {
			chunk = 0
		}
		if chunk > span.payloadLen {
			chunk = span.payloadLen
		}
		if chunk > 0 {
			copy(data[span.packetOffset+span.payloadStart:], newPES[offset:offset+chunk])
		}
		if chunk < span.payloadLen {
			clear(data[span.packetOffset+span.payloadStart+chunk : span.packetOffset+span.payloadStart+span.payloadLen])
			for index := span.packetOffset + span.payloadStart + chunk; index < span.packetOffset+span.payloadStart+span.payloadLen; index++ {
				data[index] = 0xff
			}
		}
		offset += span.payloadLen
	}
	return newPES, stats, nil
}

func cctvNALStartCodes(es []byte) [][2]int {
	starts := make([][2]int, 0, 8)
	for index := 0; index+3 < len(es); {
		switch {
		case index+4 <= len(es) && es[index] == 0 && es[index+1] == 0 && es[index+2] == 0 && es[index+3] == 1:
			starts = append(starts, [2]int{index, 4})
			index += 4
		case es[index] == 0 && es[index+1] == 0 && es[index+2] == 1:
			starts = append(starts, [2]int{index, 3})
			index += 3
		default:
			index++
		}
	}
	return starts
}

func decryptCCTVNAL(nal []byte, shouldDecrypt *bool) ([]byte, bool, error) {
	if len(nal) == 0 {
		return nal, false, nil
	}
	nalType := nal[0] & 0x1f
	if nalType == 25 {
		*shouldDecrypt = len(nal) >= 2 && nal[1] == 1
		if len(nal) >= 4 && nal[2] == 1 {
			switch nal[3] {
			case 0x06:
				// Classic grid mode.
			case 0x09:
				if *shouldDecrypt {
					return nil, false, errors.New("CCTV type-25 marker selected the unsupported new grid mode")
				}
			}
		}
		return nal, false, nil
	}
	if !*shouldDecrypt || (nalType != 1 && nalType != 5) || len(nal) < 129 {
		return nal, false, nil
	}
	rbspToEBSP, epbs := cctvRBSPMap(nal)
	if len(rbspToEBSP) < 129 {
		return nal, false, nil
	}
	key := make([]byte, 16)
	for index := range key {
		key[index] = nal[rbspToEBSP[16+index]]
	}
	changed := false
	for offset := 32; offset+80 <= len(rbspToEBSP); offset += 80 {
		var block [8]byte
		for index := range block {
			block[index] = nal[rbspToEBSP[offset+index]]
		}
		cctvTEADecrypt(block[:], key)
		for index := range block {
			nal[rbspToEBSP[offset+index]] = block[index]
		}
		changed = true
	}
	if !changed {
		return nal, false, nil
	}
	for index := len(epbs) - 1; index >= 0; index-- {
		position := epbs[index] + 2
		copy(nal[position:], nal[position+1:])
		nal = nal[:len(nal)-1]
	}
	return nal, true, nil
}

func cctvRBSPMap(nal []byte) ([]int, []int) {
	rbspToEBSP := make([]int, 0, len(nal))
	epbs := make([]int, 0, 4)
	for index := 0; index < len(nal); {
		if index+2 < len(nal) && nal[index] == 0 && nal[index+1] == 0 && nal[index+2] == 3 {
			epbs = append(epbs, index)
			rbspToEBSP = append(rbspToEBSP, index, index+1)
			index += 3
			continue
		}
		rbspToEBSP = append(rbspToEBSP, index)
		index++
	}
	return rbspToEBSP, epbs
}

func cctvTEADecrypt(block, key []byte) {
	v0 := binary.LittleEndian.Uint32(block[:4])
	v1 := binary.LittleEndian.Uint32(block[4:8])
	k0 := binary.LittleEndian.Uint32(key[0:4])
	k1 := binary.LittleEndian.Uint32(key[4:8])
	k2 := binary.LittleEndian.Uint32(key[8:12])
	k3 := binary.LittleEndian.Uint32(key[12:16])
	const delta uint32 = 0x9e3779b9
	// delta * 16 modulo 2^32, as required by the 16-round variant.
	sum := uint32(0xc6ef3720)
	for round := 0; round < 16; round++ {
		v1 -= ((v0 << 4) + k2) ^ (v0 + sum) ^ ((v0 >> 5) + k3)
		v0 -= ((v1 << 4) + k0) ^ (v1 + sum) ^ ((v1 >> 5) + k1)
		sum -= delta
	}
	binary.LittleEndian.PutUint32(block[:4], v0)
	binary.LittleEndian.PutUint32(block[4:8], v1)
}

func growCCTVAdaptationField(data []byte, packetOffset, need int) int {
	if need <= 0 || packetOffset < 0 || packetOffset+cctvTSPacketSize > len(data) {
		return 0
	}
	packet := data[packetOffset : packetOffset+cctvTSPacketSize]
	adaptationControl := (packet[3] >> 4) & 0x03
	if adaptationControl == 1 {
		adaptationLength := need - 1
		if adaptationLength > 182 {
			adaptationLength = 182
		}
		stolen := 1 + adaptationLength
		oldPayload := append([]byte(nil), packet[4:188]...)
		packet[3] = (packet[3] & 0xcf) | 0x30
		packet[4] = byte(adaptationLength)
		if adaptationLength > 0 {
			packet[5] = 0
			for index := 1; index < adaptationLength; index++ {
				packet[5+index] = 0xff
			}
		}
		newPayloadLength := 184 - stolen
		copy(packet[5+adaptationLength:], oldPayload[:newPayloadLength])
		return stolen
	}
	if adaptationControl != 3 {
		return 0
	}
	adaptationLength := int(packet[4])
	payloadStart := 5 + adaptationLength
	if payloadStart >= cctvTSPacketSize {
		return 0
	}
	oldPayloadLength := cctvTSPacketSize - payloadStart
	add := need
	if add > oldPayloadLength {
		add = oldPayloadLength
	}
	if adaptationLength+add > 182 {
		add = 182 - adaptationLength
	}
	if add <= 0 {
		return 0
	}
	oldPayload := append([]byte(nil), packet[payloadStart:188]...)
	newAdaptationLength := adaptationLength + add
	if adaptationLength == 0 {
		packet[5] = 0
		for index := 1; index < add; index++ {
			packet[5+index] = 0xff
		}
	} else {
		for index := 0; index < add; index++ {
			packet[5+adaptationLength+index] = 0xff
		}
	}
	packet[4] = byte(newAdaptationLength)
	newPayloadLength := oldPayloadLength - add
	copy(packet[5+newAdaptationLength:], oldPayload[:newPayloadLength])
	if newPayloadLength == 0 {
		packet[3] = (packet[3] & 0xcf) | 0x20
	} else {
		packet[3] = (packet[3] & 0xcf) | 0x30
	}
	return add
}
