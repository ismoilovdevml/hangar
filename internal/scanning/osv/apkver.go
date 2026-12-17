package osv

import (
	"strings"
)

// apkSuffixes are apk-tools' version suffixes in order; a version without
// a suffix sorts between rc and cvs.
var apkSuffixes = map[string]int{"alpha": -4, "beta": -3, "pre": -2, "rc": -1, "cvs": 1, "svn": 2, "git": 3, "hg": 4, "p": 5}

// apkVersion is a parsed Alpine version:
// {number}(.{number})*{letter}?(_{suffix}{number}?)*(-r{number})?.
type apkVersion struct {
	nums     []string
	letter   byte
	suffixes [][2]string // name, number
	release  string
}

func parseAPK(v string) apkVersion {
	var out apkVersion
	v = strings.TrimSpace(v)
	if i := strings.LastIndex(v, "-r"); i >= 0 && isDigits(v[i+2:]) {
		v, out.release = v[:i], v[i+2:]
	}
	main, rest, _ := strings.Cut(v, "_")
	if n := len(main); n > 0 && main[n-1] >= 'a' && main[n-1] <= 'z' {
		out.letter, main = main[n-1], main[:n-1]
	}
	out.nums = strings.Split(main, ".")
	for rest != "" {
		var s string
		s, rest, _ = strings.Cut(rest, "_")
		i := 0
		for i < len(s) && (s[i] < '0' || s[i] > '9') {
			i++
		}
		out.suffixes = append(out.suffixes, [2]string{s[:i], s[i:]})
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// cmpNumeric compares digit strings as numbers ("" is smaller than any).
func cmpNumeric(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

// CompareAPK orders Alpine package versions as apk-tools does: dotted
// numbers, then a letter (1.1.1 < 1.1.1b), then suffixes (_alpha < _beta <
// _pre < _rc < none < _cvs < _svn < _git < _hg < _p), then the -r release.
// It returns -1, 0 or +1.
func CompareAPK(a, b string) int {
	va, vb := parseAPK(a), parseAPK(b)
	for i := 0; i < len(va.nums) || i < len(vb.nums); i++ {
		switch {
		case i >= len(va.nums):
			return -1
		case i >= len(vb.nums):
			return 1
		}
		x, y := va.nums[i], vb.nums[i]
		// A later component with a leading zero compares as a decimal fraction.
		if i > 0 && (strings.HasPrefix(x, "0") || strings.HasPrefix(y, "0")) {
			if c := strings.Compare(strings.TrimRight(x, "0"), strings.TrimRight(y, "0")); c != 0 {
				return c
			}
			continue
		}
		if c := cmpNumeric(x, y); c != 0 {
			return c
		}
	}
	if va.letter != vb.letter {
		if va.letter < vb.letter {
			return -1
		}
		return 1
	}
	for i := 0; i < len(va.suffixes) || i < len(vb.suffixes); i++ {
		var sa, sb [2]string
		if i < len(va.suffixes) {
			sa = va.suffixes[i]
		}
		if i < len(vb.suffixes) {
			sb = vb.suffixes[i]
		}
		if ra, rb := apkSuffixes[sa[0]], apkSuffixes[sb[0]]; ra != rb {
			if ra < rb {
				return -1
			}
			return 1
		}
		if c := cmpNumeric(sa[1], sb[1]); c != 0 {
			return c
		}
	}
	return cmpNumeric(va.release, vb.release)
}
