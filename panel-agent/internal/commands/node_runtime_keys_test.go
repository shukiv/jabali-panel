package commands

import (
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// v4Fingerprint is the fingerprint of the first packet of a binary OpenPGP
// key: SHA-1 over 0x99, the two-byte body length and the public-key packet
// body (RFC 4880 section 12.2). It needs no gpg.
func v4Fingerprint(key []byte) (string, error) {
	if len(key) < 2 || key[0]&0x80 == 0 {
		return "", fmt.Errorf("not an OpenPGP packet")
	}
	var tag, n, off int
	if key[0]&0x40 != 0 { // new format
		tag = int(key[0] & 0x3f)
		switch l0 := int(key[1]); {
		case l0 < 192:
			n, off = l0, 2
		case l0 < 224:
			n, off = ((l0-192)<<8)+int(key[2])+192, 3
		case l0 == 255:
			n, off = int(binary.BigEndian.Uint32(key[2:6])), 6
		default:
			return "", fmt.Errorf("partial length on a key packet")
		}
	} else { // old format
		tag = int(key[0]>>2) & 0xf
		switch key[0] & 3 {
		case 0:
			n, off = int(key[1]), 2
		case 1:
			n, off = int(binary.BigEndian.Uint16(key[1:3])), 3
		case 2:
			n, off = int(binary.BigEndian.Uint32(key[1:5])), 5
		default:
			return "", fmt.Errorf("indeterminate length")
		}
	}
	if tag != 6 {
		return "", fmt.Errorf("first packet is tag %d, not a public key", tag)
	}
	body := key[off : off+n]
	if body[0] != 4 {
		return "", fmt.Errorf("key version %d, not 4", body[0])
	}
	h := sha1.New()
	h.Write([]byte{0x99, byte(n >> 8), byte(n)})
	h.Write(body)
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}

// Every committed key file is the key its name says, and the files are
// exactly the pinned fingerprints: adding or swapping a key file without
// updating the pins, or the reverse, fails here.
func TestNodeReleaseKeys_MatchThePins(t *testing.T) {
	entries, err := nodeReleaseKeyFiles.ReadDir("nodekeys")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		armored, err := nodeReleaseKeyFiles.ReadFile("nodekeys/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		key, err := dearmorPGPPublicKey(armored)
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		fpr, err := v4Fingerprint(key)
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		name := strings.TrimSuffix(e.Name(), ".asc")
		if fpr != name {
			t.Errorf("%s holds key %s", e.Name(), fpr)
		}
		files = append(files, name)
	}
	pins := append([]string(nil), nodeReleaseFingerprints...)
	sort.Strings(files)
	sort.Strings(pins)
	if strings.Join(files, ",") != strings.Join(pins, ",") {
		t.Fatalf("key files %v\ndo not match the pins %v", files, pins)
	}
	if len(pins) != 29 {
		t.Fatalf("%d pins; the release-keys commit pinned in node_runtime_keys.go has 29", len(pins))
	}
	if ring, err := nodeReleaseKeyring(); err != nil || len(ring) == 0 {
		t.Fatalf("keyring: %v (%d bytes)", err, len(ring))
	}
}

func TestDearmorPGPPublicKey_RejectsABadChecksum(t *testing.T) {
	armored, err := nodeReleaseKeyFiles.ReadFile("nodekeys/5BE8A3F6C8A5C01D106C0AD820B1A390B168D356.asc")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(armored), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "=") {
			lines[i] = "=AAAA"
		}
	}
	if _, err := dearmorPGPPublicKey([]byte(strings.Join(lines, "\n"))); err == nil {
		t.Fatal("a wrong armor checksum must be refused")
	}
	if _, err := dearmorPGPPublicKey([]byte("not a key")); err == nil {
		t.Fatal("text that is not a key block must be refused")
	}
}
