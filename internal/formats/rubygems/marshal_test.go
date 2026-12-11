package rubygems

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The quick gemspec loads in Ruby as RubyGems loads it (Gem::SafeMarshal),
// (or Marshal, before RubyGems 3.5), with the gem's name, version,
// platform, dependencies and requirements.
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
	// RubyGems 3.5+ loads quick specs with Gem::SafeMarshal; older ones with Marshal.
	script := `require "rubygems"; require "zlib"
data = Zlib::Inflate.inflate(File.binread(ARGV[0]))
s = if Gem.respond_to?(:load_safe_marshal) then Gem.load_safe_marshal; Gem::SafeMarshal.safe_load(data) else Marshal.load(data) end
puts [Gem.respond_to?(:load_safe_marshal) ? "safe" : "marshal", s.name, s.version.to_s, s.platform.to_s, s.summary, s.licenses.join(","), s.required_ruby_version.to_s,
  s.runtime_dependencies.map { |d| "#{d.name} #{d.requirement}" }.join(";"),
  s.development_dependencies.map { |d| "#{d.name} #{d.requirement}" }.join(";"), s.full_name].join("|")`
	out, err := exec.Command(ruby, "-e", script, f).CombinedOutput()
	if err != nil {
		t.Fatalf("ruby: %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(out))
	want := "safe|widget-2fa|1.2.0|x86_64-linux|A widget ✓|MIT|>= 3.1|rack < 4, >= 2.0|rspec >= 0|widget-2fa-1.2.0-x86_64-linux"
	if strings.HasPrefix(got, "marshal|") {
		// RubyGems before 3.5 reads Marshal specs itself, and sets their
		// licenses to an instance variable it never reads (@license).
		want = "marshal|widget-2fa|1.2.0|x86_64-linux|A widget ✓||>= 3.1|rack < 4, >= 2.0|rspec >= 0|widget-2fa-1.2.0-x86_64-linux"
	}
	if got != want {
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
