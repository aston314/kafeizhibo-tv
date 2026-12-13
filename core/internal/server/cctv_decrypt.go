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
	VideoPID                int
	Mode                    int
	VideoNALs               int
	DecryptedNALs           int
	TEABlocks               int
	KeeLoqBlocks            int
	OuterEscapeBytesRemoved int
}

type cctvPacketSpan struct {
	packetOffset int
	payloadStart int
	payloadLen   int
}

type cctvDecryptState struct {
	mode          int
	modeSet       bool
	shouldDecrypt bool
	stats         cctvDecryptStats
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

func findCCTVVideoPID(data []byte) int {
	type sectionState struct {
		buffer []byte
	}
	sections := make(map[int]*sectionState)
	var sectionFor func(int, []byte, bool) [][]byte
	sectionFor = func(pid int, payload []byte, unitStart bool) [][]byte {
		state := sections[pid]
		if state == nil {
			state = &sectionState{}
			sections[pid] = state
		}
		if unitStart {
			if len(payload) == 0 {
				return nil
			}
			pointer := int(payload[0])
			if 1+pointer > len(payload) {
				state.buffer = nil
				return nil
			}
			// Bytes before the pointer complete a section started in the
			// previous packet. They are uncommon in the short HLS segments,
			// but consuming them makes PAT/PMT detection safe across packets.
			if pointer > 0 && len(state.buffer) > 0 {
				state.buffer = append(state.buffer, payload[1:1+pointer]...)
			}
			payload = payload[1+pointer:]
			if len(state.buffer) > 0 {
				// A new section starts after the pointer bytes. Any incomplete
				// section is discarded rather than selecting a stale PID.
				state.buffer = nil
			}
		}
		state.buffer = append(state.buffer, payload...)
		var result [][]byte
		for len(state.buffer) >= 3 {
			if state.buffer[0] == 0xff {
				state.buffer = nil
				break
			}
			length := 3 + ((int(state.buffer[1]&0x0f) << 8) | int(state.buffer[2]))
			if length < 7 || length > 4096 {
				state.buffer = nil
				break
			}
			if len(state.buffer) < length {
				break
			}
			result = append(result, append([]byte(nil), state.buffer[:length]...))
			state.buffer = state.buffer[length:]
		}
		return result
	}

	pmtPIDs := make(map[int]bool)
	sectionsByPID := make(map[int][][]byte)
	for offset := 0; offset+cctvTSPacketSize <= len(data); offset += cctvTSPacketSize {
		packet := data[offset : offset+cctvTSPacketSize]
		pid := int(packet[1]&0x1f)<<8 | int(packet[2])
		if pid != 0 && !pmtPIDs[pid] {
			continue
		}
		control := (packet[3] >> 4) & 3
		if control&1 == 0 {
			continue
		}
		payloadStart := 4
		if control&2 != 0 {
			if payloadStart >= len(packet) {
				continue
			}
			payloadStart += 1 + int(packet[4])
		}
		if payloadStart >= len(packet) {
			continue
		}
		for _, section := range sectionFor(pid, packet[payloadStart:], packet[1]&0x40 != 0) {
			sectionsByPID[pid] = append(sectionsByPID[pid], section)
			if pid == 0 && len(section) >= 12 && section[0] == 0 {
				for index := 8; index+4 <= len(section)-4; index += 4 {
					if section[index] != 0 || section[index+1] != 0 {
						pmtPIDs[((int(section[index+2])&0x1f)<<8)|int(section[index+3])] = true
					}
				}
			}
		}
	}
	for pid, sections := range sectionsByPID {
		if pid == 0 || !pmtPIDs[pid] {
			continue
		}
		for _, section := range sections {
			if len(section) < 16 || section[0] != 2 {
				continue
			}
			programInfoLength := (int(section[10]&0x0f) << 8) | int(section[11])
			streamOffset := 12 + programInfoLength
			for streamOffset+5 <= len(section)-4 {
				streamType := section[streamOffset]
				streamPID := (int(section[streamOffset+1]&0x1f) << 8) | int(section[streamOffset+2])
				esInfoLength := (int(section[streamOffset+3]&0x0f) << 8) | int(section[streamOffset+4])
				if streamOffset+5+esInfoLength > len(section)-4 {
					break
				}
				if streamType == 0x1b {
					return streamPID
				}
				streamOffset += 5 + esInfoLength
			}
		}
	}
	return cctvVideoPID
}

// decryptCCTVTransportStream applies the CCTV live HLS transform described by
// cctv-wasm-reverse. It detects the H.264 PID from PAT/PMT when available and
// supports live SPS modes 0 through 3. The TS packet count and packet size
// remain unchanged so Media3 can continue reading the HLS playlist normally.
func decryptCCTVTransportStream(input []byte) ([]byte, cctvDecryptStats, error) {
	if !isMPEGTransportStream(input) {
		return nil, cctvDecryptStats{}, errors.New("invalid MPEG-TS segment")
	}
	data := append([]byte(nil), input...)
	videoPID := findCCTVVideoPID(data)
	stats := cctvDecryptStats{VideoPID: videoPID, Mode: -1}
	state := &cctvDecryptState{
		mode:          1,
		modeSet:       false,
		shouldDecrypt: true,
		stats:         stats,
	}
	pes := make([]byte, 0, 64<<10)
	spans := make([]cctvPacketSpan, 0, 256)
	flush := func() error {
		if len(spans) == 0 {
			pes = pes[:0]
			return nil
		}
		var err error
		pes, err = decryptCCTVPES(data, pes, spans, state)
		if err != nil {
			return err
		}
		// A private marker, when present, applies only to the following access
		// unit. The live samples normally select the mode from SPS instead.
		state.shouldDecrypt = true
		pes = pes[:0]
		spans = spans[:0]
		return nil
	}

	for offset := 0; offset < len(data); offset += cctvTSPacketSize {
		packet := data[offset : offset+cctvTSPacketSize]
		pid := int(packet[1]&0x1f)<<8 | int(packet[2])
		if pid != videoPID {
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
	stats = state.stats
	stats.VideoPID = videoPID
	if !state.modeSet {
		stats.Mode = -1
	}
	return data, stats, nil
}

func decryptCCTVPES(data, pes []byte, spans []cctvPacketSpan, state *cctvDecryptState) ([]byte, error) {
	baseSkip := 0
	if len(pes) >= 9 && pes[0] == 0 && pes[1] == 0 && pes[2] == 1 {
		baseSkip = 9 + int(pes[8])
	}
	if baseSkip > len(pes) {
		return pes, nil
	}
	header := append([]byte(nil), pes[:baseSkip]...)
	es := pes[baseSkip:]
	starts := cctvNALStartCodes(es)
	if len(starts) == 0 {
		return pes, nil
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
			raw := es[nalStart:end]
			nalEnd := len(raw)
			for nalEnd > 0 && raw[nalEnd-1] == 0 {
				nalEnd--
			}
			nal := append([]byte(nil), raw[:nalEnd]...)
			trailing := raw[nalEnd:]
			var err error
			nal, err = decryptCCTVNAL(nal, state)
			if err != nil {
				return nil, err
			}
			newES = append(newES, nal...)
			newES = append(newES, trailing...)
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
		return nil, errors.New("CCTV PES grew while decrypting")
	}
	if len(newPES) >= 6 && newPES[0] == 0 && newPES[1] == 0 && newPES[2] == 1 {
		declaredSize := int(newPES[4])<<8 | int(newPES[5])
		if declaredSize != 0 {
			newSize := len(newPES) - 6
			if newSize > 0xffff {
				return nil, errors.New("CCTV PES length overflow")
			}
			newPES[4] = byte(newSize >> 8)
			newPES[5] = byte(newSize)
		}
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
			for index := span.packetOffset + span.payloadStart + chunk; index < span.packetOffset+span.payloadStart+span.payloadLen; index++ {
				data[index] = 0xff
			}
		}
		offset += span.payloadLen
	}
	return newPES, nil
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

func decryptCCTVNAL(nal []byte, state *cctvDecryptState) ([]byte, error) {
	if len(nal) == 0 {
		return nal, nil
	}
	nalType := nal[0] & 0x1f
	state.stats.VideoNALs++
	if nalType == 7 {
		if len(nal) >= 3 {
			state.mode = int(nal[2] & 3)
			state.modeSet = true
			state.stats.Mode = state.mode
			// CCTV uses reserved_zero_2bits for its encryption mode. Once
			// captured, restore the H.264 value before exposing the SPS to
			// decoders or HLS transmuxers (for example avc1.640228 -> 640028).
			// Keep the six constraint flags intact.
			nal[2] &= 0xfc
		}
		return nal, nil
	}
	if nalType == 25 {
		state.shouldDecrypt = len(nal) >= 2 && nal[1] == 1
		if len(nal) >= 4 && nal[2] == 1 {
			switch nal[3] {
			case 0x06:
				// Classic grid mode.
			case 0x09:
				if state.shouldDecrypt {
					return nil, errors.New("CCTV type-25 marker selected the unsupported new grid mode")
				}
			}
		}
		return nal, nil
	}
	if !state.shouldDecrypt || (nalType != 1 && nalType != 5) || len(nal) < 129 {
		return nal, nil
	}
	data, removed := cctvUnescapeNAL(nal)
	state.stats.OuterEscapeBytesRemoved += removed
	if len(data) < 40 {
		return nal, nil
	}
	mode := state.mode
	if !state.modeSet {
		mode = 1
	}
	if mode == 0 {
		return nal, nil
	}
	switch mode {
	case 1:
		if len(data) < 32 {
			return nal, nil
		}
		key := data[16:32]
		for offset := 32; offset+8 <= len(data); offset += 80 {
			cctvTEADecrypt(data[offset:offset+8], key)
			state.stats.TEABlocks++
		}
	case 2:
		stride, keyOffset := cctvMode2Params(data)
		if nalType == 1 {
			key := binary.LittleEndian.Uint64(data[keyOffset : keyOffset+8])
			for offset := 32; offset < len(data)-16; offset += stride {
				cctvKeeLoqDecrypt32(data[offset:offset+4], key)
				state.stats.KeeLoqBlocks++
			}
		} else {
			key := data[keyOffset : keyOffset+16]
			for offset := 32; offset < len(data)-16; offset += stride {
				cctvTEADecrypt(data[offset:offset+8], key)
				state.stats.TEABlocks++
			}
		}
	case 3:
		stride, keyOffset := cctvMode3Params(data)
		if nalType == 5 {
			key := uint64(binary.LittleEndian.Uint32(data[keyOffset : keyOffset+4]))
			for offset := 32; offset < len(data)-16; offset += stride {
				cctvKeeLoqDecrypt32(data[offset:offset+4], key)
				state.stats.KeeLoqBlocks++
			}
		} else {
			key := data[keyOffset : keyOffset+16]
			for offset := 32; offset < len(data)-16; offset += stride {
				cctvTEADecrypt(data[offset:offset+8], key)
				state.stats.TEABlocks++
			}
		}
	default:
		return nil, errors.New("unsupported CCTV SPS encryption mode")
	}
	state.stats.DecryptedNALs++
	return data, nil
}

func cctvUnescapeNAL(nal []byte) ([]byte, int) {
	data := make([]byte, 0, len(nal))
	removed := 0
	for index := 0; index < len(nal); index++ {
		if index+2 < len(nal) && nal[index] == 0 && nal[index+1] == 0 && nal[index+2] == 3 &&
			index+3 < len(nal) && nal[index+3] <= 3 {
			data = append(data, 0, 0)
			index += 2
			removed++
			continue
		}
		data = append(data, nal[index])
	}
	return data, removed
}

func cctvMode2Params(data []byte) (int, int) {
	arr := [4]int{160, 192, 224, 256}
	base := int(data[0] & 7)
	v0 := binary.LittleEndian.Uint32(data[base : base+4])
	values := [4]uint32{
		v0,
		binary.LittleEndian.Uint32(data[base+1 : base+5]),
		binary.LittleEndian.Uint32(data[base+2 : base+6]),
		binary.LittleEndian.Uint32(data[base+3 : base+7]),
	}
	limits := [4]uint32{160, 192, 224, 256}
	thresholds := [4]uint32{80, 96, 112, 128}
	for index := range arr {
		if remainder := values[index] % limits[index]; remainder > thresholds[index] {
			arr[index] = int(remainder)
		}
	}
	return arr[v0&3], base
}

func cctvMode3Params(data []byte) (int, int) {
	arr := [5]int{160, 192, 224, 256, 288}
	keyOffset := int(data[0]&7) + 8
	cctvMode3DecryptKeyWord(data, keyOffset)
	v0 := binary.LittleEndian.Uint32(data[keyOffset : keyOffset+4])
	values := [5]uint32{
		v0,
		binary.LittleEndian.Uint32(data[keyOffset+1 : keyOffset+5]),
		binary.LittleEndian.Uint32(data[keyOffset+2 : keyOffset+6]),
		binary.LittleEndian.Uint32(data[keyOffset+3 : keyOffset+7]),
		binary.LittleEndian.Uint32(data[keyOffset+4 : keyOffset+8]),
	}
	limits := [5]uint32{160, 192, 224, 256, 288}
	thresholds := [5]uint32{80, 96, 112, 128, 144}
	for index := range arr {
		if remainder := values[index] % limits[index]; remainder > thresholds[index] {
			arr[index] = int(remainder)
		}
	}
	return arr[v0%5], keyOffset
}

func cctvMode3DecryptKeyWord(data []byte, targetOffset int) {
	rol16 := func(value uint16, bits uint) uint16 {
		return value<<bits | value>>(16-bits)
	}
	ror16 := func(value uint16, bits uint) uint16 {
		return value>>bits | value<<(16-bits)
	}
	k0 := binary.LittleEndian.Uint16(data[0:2])
	l := [4]uint16{
		k0,
		binary.LittleEndian.Uint16(data[2:4]),
		binary.LittleEndian.Uint16(data[4:6]),
		binary.LittleEndian.Uint16(data[6:8]),
	}
	roundKeys := [22]uint16{}
	roundKeys[0] = k0 ^ 4951
	roundKeys[1] = l[1] ^ 9320
	roundKeys[2] = l[2] ^ 0x9be1
	roundKeys[3] = l[3] ^ 0xace1
	kCurrent := k0
	for index := 0; index < 18; index++ {
		slot := index & 3
		t := ror16(kCurrent, 7) ^ l[slot]
		next := rol16(t, 2) ^ (kCurrent ^ uint16(index))
		l[slot] = uint16(index) ^ t
		roundKeys[index+4] = uint16(index*17) ^ next
		kCurrent = next
	}
	left := binary.LittleEndian.Uint16(data[targetOffset : targetOffset+2])
	right := binary.LittleEndian.Uint16(data[targetOffset+2 : targetOffset+4])
	left, right = right, left
	for index := 18; index >= 0; index-- {
		key := roundKeys[index]
		newLeft := ror16(left^key, 5)
		newRight := ror16(uint16(right-key-newLeft), 5)
		left, right = newLeft, newRight
	}
	inv := cctvMode3InverseSBox()
	data[targetOffset] = inv[byte(left)]
	data[targetOffset+1] = inv[byte(left>>8)]
	data[targetOffset+2] = inv[byte(right)]
	data[targetOffset+3] = inv[byte(right>>8)]
}

func cctvMode3InverseSBox() [256]byte {
	var sbox [256]byte
	for index := range sbox {
		sbox[index] = byte(index)
	}
	const mask32 = uint64(0xffffffff)
	for index := 255; index > 0; index-- {
		value := (uint64(index)*1103515245 + 12345) & mask32
		swap := int(value % uint64(index+1))
		sbox[index], sbox[swap] = sbox[swap], sbox[index]
	}
	var inverse [256]byte
	for index, value := range sbox {
		inverse[value] = byte(index)
	}
	return inverse
}

func cctvKeeLoqDecrypt32(block []byte, key uint64) {
	x := binary.LittleEndian.Uint32(block)
	const nlf uint32 = 0x3a5c742e
	for round := 0; round < 16; round++ {
		keyBit := (key >> uint((15-round)&63)) & 1
		index := (x & 1) | ((x >> 7) & 2) | ((x >> 17) & 4) | ((x >> 22) & 8) | ((x >> 26) & 16)
		nlfBit := (nlf >> index) & 1
		x = (x<<1 | x>>31) ^ (x>>15)&1 ^ uint32(keyBit) ^ nlfBit
	}
	binary.LittleEndian.PutUint32(block, x)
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
	sum := uint32(0xe3779b90)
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
