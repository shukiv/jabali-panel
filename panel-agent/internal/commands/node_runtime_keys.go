package commands

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

// The Node.js release keys: the public keys of the people who sign Node.js
// releases, copied from github.com/nodejs/release-keys (keys/*.asc at
// 481637f813e912c4aa3622d7964ab426c97b8e8d). They sign SHASUMS256.txt, the
// list of every release file's sha256. A Jabali update adds a new releaser's
// key: the agent never fetches keys.
//
//go:embed nodekeys/*.asc
var nodeReleaseKeyFiles embed.FS

// nodeReleaseFingerprints are the primary-key fingerprints a SHASUMS256.txt
// signature must come from. gpgv checks the signature against the keyring
// built from the files above, and the agent then checks that the signer's
// primary key is one of these. TestNodeReleaseKeys_MatchThePins keeps the
// files and this list the same.
var nodeReleaseFingerprints = []string{
	"108F52B48DB57BB0CC439B2997B01419BD92F80A",
	"114F43EE0176B71C7BC219DD50A3051F888C628D",
	"141F07595B7B3FFE74309A937405533BE57C7D57",
	"1C050899334244A8AF75E53792EF661D867B9DFA",
	"4ED778F539E3634C779C87C6D7062848A1AB005C",
	"56730D5401028683275BD23C23EFEFE93C4CFFFE",
	"5BE8A3F6C8A5C01D106C0AD820B1A390B168D356",
	"61FC681DFB92A079F1685E77973F295594EC4689",
	"655F3B5C1FB3FA8D1A0CA6BDE4A7D232B936D2FD",
	"71DCFD284A79C3B38668286BC97EC7A07EDE3FC1",
	"74F12602B6F1C4E913FAA37AD3A89613643B6201",
	"77984A986EBC2AA786BC0F66B01FBB92821C587A",
	"7937DFD2AB06298B2293C3187D33FF9D0246406D",
	"890C08DB8579162FEE0DF9DB8BEAB4DFCF555EF4",
	"8FCCA13FEF1D0C2E91008E09770F7A9A5AE15600",
	"93C7E9E91B49E432C2F75674B0A78B0A6C481CF6",
	"94AE36675C464D64BAFA68DD7434390BDBE9B9C5",
	"9554F04D7259F04124DE6B476D5A82AC7E37093B",
	"A363A499291CBBC940DD62E41F10027AF002F8B0",
	"A48C2BEE680E841632CD4E44F07496B3EB3C1762",
	"B9AE9905FFD7803F25714661B63B535A4C206CA9",
	"B9E2F5981AA6E0CD28160D9FF13993A75599653C",
	"C0D6248439F1D5604AAFFB4021D900FFDB233756",
	"C4F0DFFF4E8C1A8236409D08E73BC641CC11F4C8",
	"C82FA3AE1CBEDC6BE46B9360C43CEC45C17AB93C",
	"CC68F5A3106FF448322E48ED27F5E38D5B0A215F",
	"DD792F5973C6DE52C432CBDAC77ABFA00DDBF2B7",
	"DD8F2338BAE7501E3DD5AC78C273792F7D83545D",
	"FD3A5288F042B6850C66B31F09FE44734EB7990E",
}

// nodeReleaseKeyring is the binary keyring gpgv reads: every embedded key,
// dearmored, one after another.
func nodeReleaseKeyring() ([]byte, error) {
	entries, err := nodeReleaseKeyFiles.ReadDir("nodekeys")
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	var ring bytes.Buffer
	for _, name := range names {
		armored, err := nodeReleaseKeyFiles.ReadFile("nodekeys/" + name)
		if err != nil {
			return nil, err
		}
		key, err := dearmorPGPPublicKey(armored)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		ring.Write(key)
	}
	return ring.Bytes(), nil
}

// dearmorPGPPublicKey decodes one ASCII-armored public key block (RFC 4880
// section 6) and checks its CRC-24 when it has one.
func dearmorPGPPublicKey(armored []byte) ([]byte, error) {
	const begin, end = "-----BEGIN PGP PUBLIC KEY BLOCK-----", "-----END PGP PUBLIC KEY BLOCK-----"
	sc := bufio.NewScanner(bytes.NewReader(armored))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	state := 0 // 0 before begin, 1 headers, 2 body, 3 done
	var body strings.Builder
	crc := ""
	for state != 3 && sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r \t")
		switch state {
		case 0:
			if line == begin {
				state = 1
			}
		case 1:
			if line == "" {
				state = 2
			}
		case 2:
			switch {
			case line == end:
				state = 3
			case strings.HasPrefix(line, "="):
				crc = line[1:]
			default:
				body.WriteString(line)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if state != 3 {
		return nil, fmt.Errorf("not an armored public key block")
	}
	data, err := base64.StdEncoding.DecodeString(body.String())
	if err != nil {
		return nil, fmt.Errorf("armor body: %w", err)
	}
	if crc != "" {
		want, err := base64.StdEncoding.DecodeString(crc)
		if err != nil || len(want) != 3 {
			return nil, fmt.Errorf("armor checksum is malformed")
		}
		got := crc24(data)
		if byte(got>>16) != want[0] || byte(got>>8) != want[1] || byte(got) != want[2] {
			return nil, fmt.Errorf("armor checksum mismatch")
		}
	}
	return data, nil
}

// crc24 is the OpenPGP armor checksum (RFC 4880 section 6.1).
func crc24(b []byte) uint32 {
	crc := uint32(0xB704CE)
	for _, c := range b {
		crc ^= uint32(c) << 16
		for i := 0; i < 8; i++ {
			crc <<= 1
			if crc&0x1000000 != 0 {
				crc ^= 0x1864CFB
			}
		}
	}
	return crc & 0xFFFFFF
}
