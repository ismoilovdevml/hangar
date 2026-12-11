package rubygems

import (
	"bytes"
	"compress/zlib"
	"strings"
)

// The quick gemspec (quick/Marshal.4.8/<name>-<version>.gemspec.rz) is a
// Gem::Specification in Ruby's Marshal format, zlib-compressed. gem install
// reads it for every gem it installs, also with the compact index. Hangar
// writes the subset Gem::SafeMarshal accepts: a user-dumped
// Gem::Specification (_dump: an array of its fields), Gem::Version and
// Gem::Requirement (marshal_dump: arrays), Gem::Dependency objects with
// their instance variables, strings, symbols, arrays, hashes, nil, true and
// small integers.

// rubyClass is a value Marshal writes as an instance of a class.
type (
	rbSymbol   string
	rbUserDump struct { // 'u': the class's _dump string
		class string
		data  []byte
	}
	rbUserMarshal struct { // 'U': the class's marshal_dump value
		class string
		value any
	}
	rbObject struct { // 'o': instance variables
		class string
		ivars [][2]any // name (with @) and value
	}
)

type marshaler struct{ b bytes.Buffer }

func marshalDump(v any) []byte {
	var m marshaler
	m.b.Write([]byte{4, 8})
	m.value(v)
	return m.b.Bytes()
}

func (m *marshaler) int(n int) {
	switch {
	case n == 0:
		m.b.WriteByte(0)
	case n > 0 && n < 123:
		m.b.WriteByte(byte(n + 5))
	case n < 0 && n > -124:
		m.b.WriteByte(byte(n - 5)) //nolint:gosec // in range: Marshal writes these as one byte
	default:
		var raw []byte
		x := n
		for i := 0; i < 4; i++ {
			raw = append(raw, byte(x&0xff))
			x >>= 8
			if (n >= 0 && x == 0) || (n < 0 && x == -1) {
				break
			}
		}
		if n >= 0 {
			m.b.WriteByte(byte(len(raw))) //nolint:gosec // in range: Marshal writes these as one byte
		} else {
			m.b.WriteByte(byte(256 - len(raw))) //nolint:gosec // in range: Marshal writes these as one byte
		}
		m.b.Write(raw)
	}
}

func (m *marshaler) bytes(s []byte) {
	m.int(len(s))
	m.b.Write(s)
}

func (m *marshaler) value(v any) {
	switch x := v.(type) {
	case nil:
		m.b.WriteByte('0')
	case bool:
		if x {
			m.b.WriteByte('T')
		} else {
			m.b.WriteByte('F')
		}
	case int:
		m.b.WriteByte('i')
		m.int(x)
	case string:
		// A UTF-8 string: the instance variable E (true) carries the encoding.
		m.b.WriteByte('I')
		m.b.WriteByte('"')
		m.bytes([]byte(x))
		m.int(1)
		m.value(rbSymbol("E"))
		m.b.WriteByte('T')
	case rbSymbol:
		m.b.WriteByte(':')
		m.bytes([]byte(x))
	case []any:
		m.b.WriteByte('[')
		m.int(len(x))
		for _, e := range x {
			m.value(e)
		}
	case [][2]any: // a hash, in order
		m.b.WriteByte('{')
		m.int(len(x))
		for _, kv := range x {
			m.value(kv[0])
			m.value(kv[1])
		}
	case rbUserDump:
		m.b.WriteByte('u')
		m.value(rbSymbol(x.class))
		m.bytes(x.data)
	case rbUserMarshal:
		m.b.WriteByte('U')
		m.value(rbSymbol(x.class))
		m.value(x.value)
	case rbObject:
		m.b.WriteByte('o')
		m.value(rbSymbol(x.class))
		m.int(len(x.ivars))
		for _, iv := range x.ivars {
			m.value(rbSymbol(iv[0].(string)))
			m.value(iv[1])
		}
	default:
		panic("rubygems: cannot marshal a value of this type")
	}
}

func rbVersion(v string) rbUserMarshal {
	return rbUserMarshal{class: "Gem::Version", value: []any{v}}
}

// rbRequirement is a Gem::Requirement of requirements such as "~> 1.2"
// (">= 0" when there are none).
func rbRequirement(reqs []string) rbUserMarshal {
	var pairs []any
	for _, r := range reqs {
		op, ver, ok := strings.Cut(strings.TrimSpace(r), " ")
		if !ok {
			continue
		}
		pairs = append(pairs, []any{op, rbVersion(strings.TrimSpace(ver))})
	}
	if len(pairs) == 0 {
		pairs = []any{[]any{">=", rbVersion("0")}}
	}
	return rbUserMarshal{class: "Gem::Requirement", value: []any{pairs}}
}

func rbStrings(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// quickSpec is the zlib-compressed Marshal of s as a Gem::Specification,
// the body of its quick/Marshal.4.8 gemspec.
func quickSpec(s *spec) ([]byte, error) {
	platform := s.Platform
	if platform == "" {
		platform = "ruby"
	}
	deps := []any{}
	add := func(ds []dependency, typ string) {
		for _, d := range ds {
			req := rbRequirement(d.Requirements)
			deps = append(deps, rbObject{class: "Gem::Dependency", ivars: [][2]any{
				{"@name", d.Name}, {"@requirement", req}, {"@type", rbSymbol(typ)}, {"@prerelease", false},
			}})
		}
	}
	add(s.Deps, "runtime")
	add(s.DevDependencies, "development")
	fields := []any{
		"3.6.0",                       // rubygems_version the spec was written for
		4,                             // specification_version
		s.Name,                        // name
		rbVersion(s.Version),          // version
		nil,                           // date
		s.Summary,                     // summary
		rbRequirement(s.RequiredRuby), // required_ruby_version
		rbRequirement(s.RequiredGems), // required_rubygems_version
		platform,                      // original_platform
		deps,                          // dependencies
		"",                            // rubyforge_project
		nil,                           // email
		rbStrings(s.Authors),          // authors
		s.Summary,                     // description
		s.Homepage,                    // homepage
		true,                          // has_rdoc
		platform,                      // new_platform
		rbStrings(s.Licenses),         // licenses
		[][2]any{},                    // metadata
	}
	dumped := marshalDump(rbUserDump{class: "Gem::Specification", data: marshalDump(fields)})
	var out bytes.Buffer
	zw := zlib.NewWriter(&out)
	if _, err := zw.Write(dumped); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
