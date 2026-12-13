package server

import (
	"bytes"
	"fmt"
	"testing"
)

func TestCCTVSPSRemovesEncryptionModeAndPreservesConstraintFlags(t *testing.T) {
	for mode := 0; mode <= 3; mode++ {
		for _, constraints := range []byte{0, 0x0c, 0x90, 0xfc} {
			t.Run(fmt.Sprintf("mode%d/flags%02x", mode, constraints), func(t *testing.T) {
				state := &cctvDecryptState{shouldDecrypt: true}
				sps := []byte{0x67, 0x64, constraints | byte(mode), 0x28, 0xac, 0x2c}
				got, err := decryptCCTVNAL(sps, state)
				if err != nil {
					t.Fatal(err)
				}
				if !state.modeSet || state.mode != mode || state.stats.Mode != mode {
					t.Fatalf("encryption mode was not captured: %+v", state)
				}
				want := []byte{0x67, 0x64, constraints, 0x28, 0xac, 0x2c}
				if !bytes.Equal(got, want) {
					t.Fatalf("SPS=%x want %x", got, want)
				}
				// Subsequent slices must still use the captured mode after
				// the mode bits have been removed from the outgoing SPS.
				slice := bytes.Repeat([]byte{0x55}, 256)
				slice[0] = 0x65
				if _, err := decryptCCTVNAL(slice, state); err != nil {
					t.Fatal(err)
				}
				if mode == 0 && state.stats.DecryptedNALs != 0 {
					t.Fatal("clear slice was decrypted")
				}
				if mode != 0 && state.stats.DecryptedNALs != 1 {
					t.Fatal("encrypted slice did not use the captured mode")
				}
			})
		}
	}
}

func TestCCTVTransportStreamWritesNormalizedSPS(t *testing.T) {
	packet := bytes.Repeat([]byte{0xff}, cctvTSPacketSize)
	packet[0] = 0x47
	packet[1] = 0x40 | byte(cctvVideoPID>>8)
	packet[2] = byte(cctvVideoPID & 0xff)
	packet[3] = 0x30
	pes := []byte{
		0, 0, 1, 0xe0, 0, 0, 0x80, 0, 0,
		0, 0, 0, 1, 0x67, 0x64, 0x02, 0x28, 0xac, 0x2c,
	}
	packet[4] = byte(cctvTSPacketSize - 5 - len(pes))
	packet[5] = 0
	copy(packet[cctvTSPacketSize-len(pes):], pes)
	original := append([]byte(nil), packet...)
	got, stats, err := decryptCCTVTransportStream(packet)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(packet, original) {
		t.Fatal("input transport stream was modified")
	}
	if !isMPEGTransportStream(got) || len(got) != len(packet) {
		t.Fatal("transport packet layout changed")
	}
	if stats.Mode != 2 {
		t.Fatalf("mode=%d want 2", stats.Mode)
	}
	if !bytes.Contains(got, []byte{0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0xac, 0x2c}) {
		t.Fatal("normalized SPS was not written into the transport stream")
	}
}

func TestFindCCTVVideoPIDFromPATAndPMT(t *testing.T) {
	pat := make([]byte, 17)
	pat[0] = 0x00
	pat[1] = 0xb0
	pat[2] = 14
	pat[8] = 0x00
	pat[9] = 0x01
	pat[10] = 0xe1
	pat[11] = 0x00 // PMT PID 0x100.

	pmt := make([]byte, 21)
	pmt[0] = 0x02
	pmt[1] = 0xb0
	pmt[2] = 18
	pmt[8] = 0xe1
	pmt[9] = 0x00 // PCR PID 0x100.
	pmt[12] = 0x1b
	pmt[13] = 0xe1
	pmt[14] = 0x01 // H.264 video PID 0x101.

	makePacket := func(pid int, section []byte) []byte {
		packet := bytes.Repeat([]byte{0xff}, cctvTSPacketSize)
		packet[0] = 0x47
		packet[1] = byte(pid >> 8)
		packet[2] = byte(pid)
		packet[1] |= 0x40 // payload-unit start
		packet[3] = 0x10
		packet[4] = 0
		copy(packet[5:], section)
		return packet
	}

	data := append(makePacket(0, pat), makePacket(0x100, pmt)...)
	if got := findCCTVVideoPID(data); got != 0x101 {
		t.Fatalf("video PID=%#x want %#x", got, 0x101)
	}
}

func TestFindCCTVVideoPIDFallsBackToLegacyPID(t *testing.T) {
	packet := bytes.Repeat([]byte{0xff}, cctvTSPacketSize)
	packet[0] = 0x47
	if got := findCCTVVideoPID(packet); got != cctvVideoPID {
		t.Fatalf("video PID=%#x want %#x", got, cctvVideoPID)
	}
}
