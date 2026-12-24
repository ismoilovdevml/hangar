package auth

import (
	"encoding/xml"
	"net/url"
	"strings"
	"testing"
	"time"
)

// RFC 6238 Appendix B, the SHA-1 rows. The RFC prints eight digits; six
// digits are the same value modulo 10^6, its last six digits.
func TestTOTPRFC6238Vectors(t *testing.T) {
	key := []byte("12345678901234567890")
	for _, tc := range []struct {
		unix  int64
		eight string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	} {
		at := time.Unix(tc.unix, 0).UTC()
		if got := hotp(key, uint64(totpStep(at)), 8); got != tc.eight {
			t.Errorf("T=%d: 8 digits %s, want %s", tc.unix, got, tc.eight)
		}
		want := tc.eight[2:]
		if got := totpCode(key, totpStep(at)); got != want {
			t.Errorf("T=%d: code %s, want %s", tc.unix, got, want)
		}
		step, ok := totpMatch(key, want, at)
		if !ok || step != totpStep(at) {
			t.Errorf("T=%d: match = %d %v", tc.unix, step, ok)
		}
	}
}

func TestTOTPMatchDrift(t *testing.T) {
	key := []byte("12345678901234567890")
	now := time.Unix(1234567890, 0)
	cur := totpStep(now)
	for d, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		step, ok := totpMatch(key, totpCode(key, cur+d), now)
		if ok != want || (ok && step != cur+d) {
			t.Errorf("drift %d: %d %v, want %v", d, step, ok, want)
		}
	}
	for _, bad := range []string{"", "12345", "1234567", "12345a", " 12345", "abcdef"} {
		if _, ok := totpMatch(key, bad, now); ok {
			t.Errorf("%q matched", bad)
		}
	}
}

func TestTOTPURIAndQR(t *testing.T) {
	secret := totpEncoding.EncodeToString(make([]byte, totpSecretLen))
	if len(secret) != 32 || strings.Contains(secret, "=") {
		t.Fatalf("secret %q", secret)
	}
	uri := totpURI(secret, "alice", "hangar.example.com")
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Path != "/Hangar:alice@hangar.example.com" ||
		q.Get("secret") != secret || q.Get("issuer") != "Hangar" || q.Get("digits") != "6" || q.Get("period") != "30" || q.Get("algorithm") != "SHA1" {
		t.Fatalf("uri = %s", uri)
	}
	svg, err := qrSVG(uri)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		XMLName xml.Name `xml:"svg"`
		ViewBox string   `xml:"viewBox,attr"`
		Path    struct {
			D string `xml:"d,attr"`
		} `xml:"path"`
	}
	if err := xml.Unmarshal([]byte(svg), &doc); err != nil {
		t.Fatalf("svg does not parse: %v", err)
	}
	if !strings.HasPrefix(doc.ViewBox, "0 0 ") || !strings.HasPrefix(doc.Path.D, "M") || strings.Contains(svg, "<script") {
		t.Fatalf("svg = %.200s", svg)
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, err := newRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != recoveryCodeCount {
		t.Fatalf("%d codes", len(codes))
	}
	seen := map[string]bool{}
	for _, c := range codes {
		plain := strings.ReplaceAll(c, "-", "")
		if len(c) != recoveryCodeLen+1 || len(plain) != recoveryCodeLen || seen[c] {
			t.Fatalf("code %q", c)
		}
		seen[c] = true
		for _, r := range plain {
			if !strings.ContainsRune(recoveryAlphabet, r) || strings.ContainsRune("0o1lij", r) {
				t.Fatalf("code %q has %q", c, r)
			}
		}
		// Case, spaces and dashes do not matter.
		if string(recoveryHash(c)) != string(recoveryHash(" "+strings.ToUpper(plain[:3])+" "+plain[3:])) {
			t.Fatalf("hash of %q depends on spelling", c)
		}
	}
}
