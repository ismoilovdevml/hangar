package osv

import "testing"

func TestCompareAPK(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.1.1", "1.1.1b-r1", -1},
		{"3.3.1-r0", "1.1.1b-r1", 1},
		{"1.1.1b-r1", "1.1.1b-r2", -1},
		{"1.1.1w-r0", "3.0.0-r0", -1},
		{"2.0_rc1-r0", "2.0-r0", -1},
		{"2.0_alpha2", "2.0_beta1", -1},
		{"2.0_p1-r0", "2.0-r5", 1},
		{"1.36.1-r29", "1.36.1-r30", -1},
		{"1.10", "1.9", 1},
		{"1.02", "1.1", -1},
		{"8.9.0-r0", "8.9.0-r0", 0},
		{"5.36-r0", "5.4", 1},
	} {
		if got := CompareAPK(c.a, c.b); got != c.want {
			t.Errorf("CompareAPK(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := CompareAPK(c.b, c.a); got != -c.want {
			t.Errorf("CompareAPK(%s, %s) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
	if SchemeOf("Alpine:v3.20") != SchemeAPK || CompareFor("Alpine:v3.20", "1.1.1b", "1.1.1") != 1 {
		t.Fatal("Alpine ecosystems do not compare as apk")
	}
}
