package rubygems

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The quick gemspec loads in Ruby as RubyGems loads it (Gem::SafeMarshal),
// with the gem's name, version, platform, dependencies and requirements.
// Runs when ruby is on PATH.
func TestQuickSpecLoadsInRuby(t *testing.T) {
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Skip("ruby is not installed")
	}
	s := &spec{Name: "widget-2fa", Version: "1.2.0", Platform: "x86_64-linux", Summary: "A widget ✓",
		Homepage: "https://acme.example", Authors: []string{"Acme"}, Licenses: []string{"MIT"},
		RequiredRuby: []string{">= 3.1"}, Deps: []dependency{{Name: "rack", Requirements: []string{"< 4", ">= 2.0"}}},
		DevDependencies: []dependency{{Name: "rspec", Requirements: nil}}}
	body, err := quickSpec(s)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "widget.gemspec.rz")
	if err := os.WriteFile(f, body, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `require "rubygems"; require "zlib"; Gem.load_safe_marshal
s = Gem::SafeMarshal.safe_load(Zlib::Inflate.inflate(File.binread(ARGV[0])))
puts [s.name, s.version.to_s, s.platform.to_s, s.summary, s.licenses.join(","), s.required_ruby_version.to_s,
  s.runtime_dependencies.map { |d| "#{d.name} #{d.requirement}" }.join(";"),
  s.development_dependencies.map { |d| "#{d.name} #{d.requirement}" }.join(";"), s.full_name].join("|")`
	out, err := exec.Command(ruby, "-e", script, f).CombinedOutput()
	if err != nil {
		t.Fatalf("ruby: %v\n%s", err, out)
	}
	want := "widget-2fa|1.2.0|x86_64-linux|A widget ✓|MIT|>= 3.1|rack < 4, >= 2.0|rspec >= 0|widget-2fa-1.2.0-x86_64-linux"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("ruby read\n%s\nwant\n%s", got, want)
	}
}

func TestMarshalInt(t *testing.T) {
	for n, want := range map[int]string{0: "\x00", 1: "\x06", 122: "\x7f", 123: "\x01\x7b", 256: "\x02\x00\x01", -1: "\xfa", -124: "\xff\x84"} {
		var m marshaler
		m.int(n)
		if got := m.b.String(); got != want {
			t.Errorf("int(%d) = %q, want %q", n, got, want)
		}
	}
}
