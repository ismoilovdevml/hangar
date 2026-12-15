package maven_test

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats/maven"
)

// signer is a release manager's key: its armored public key (a KEYS file
// entry) and detached signatures made with it.
type signer struct {
	e      *openpgp.Entity
	public string
}

func newSigner(t *testing.T, name string) *signer {
	t.Helper()
	e, err := openpgp.NewEntity(name, "", name+"@apache.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w, err := armor.Encode(&b, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	return &signer{e: e, public: b.String()}
}

func (s *signer) sign(t *testing.T, body string) string {
	t.Helper()
	var b bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&b, s.e, strings.NewReader(body), nil); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A proxy with remote_keys caches an artifact only with a valid .asc by one
// of the keys: a wrong signer, a signature of other bytes and a missing
// signature are refused (502) and not cached.
func TestProxyVerifiesSignatures(t *testing.T) {
	f := newFixture(t)
	rm := newRemote()
	release, stranger := newSigner(t, "release"), newSigner(t, "stranger")
	files := map[string]string{
		"org/apache/kafka/3.9.0/kafka-3.9.0.jar":         "kafka bytes",
		"org/apache/kafka/3.9.0/kafka-3.9.0.pom":         pom("org.apache", "kafka", "3.9.0", "jar"),
		"org/apache/evil/1.0/evil-1.0.jar":               "evil bytes",
		"org/apache/swapped/1.0/swapped-1.0.jar":         "new bytes",
		"org/apache/unsigned/1.0/unsigned-1.0.jar":       "unsigned bytes",
		"org/apache/kafka/maven-metadata.xml":            clientMetadata("org.apache", "kafka", "3.9.0"),
		"org/apache/kafka/3.9.0/kafka-3.9.0-sources.jar": "sources",
	}
	for p, body := range files {
		rm.set(p, body)
	}
	for _, p := range []string{"org/apache/kafka/3.9.0/kafka-3.9.0.jar", "org/apache/kafka/3.9.0/kafka-3.9.0.pom", "org/apache/kafka/3.9.0/kafka-3.9.0-sources.jar"} {
		rm.set(p+".asc", release.sign(t, files[p]))
	}
	rm.set("org/apache/evil/1.0/evil-1.0.jar.asc", stranger.sign(t, "evil bytes"))
	rm.set("org/apache/swapped/1.0/swapped-1.0.jar.asc", release.sign(t, "old bytes"))
	f.addProxy("apache", rm, core.ProxyConfig{}, map[string]any{"remote_keys": []any{release.public}})
	auth := user + ":" + pass

	if got := f.getVerified("apache/org/apache/kafka/3.9.0/kafka-3.9.0.jar", auth); got != "kafka bytes" {
		t.Fatalf("signed jar = %q", got)
	}
	f.getVerified("apache/org/apache/kafka/3.9.0/kafka-3.9.0.pom", auth)
	f.getVerified("apache/org/apache/kafka/3.9.0/kafka-3.9.0-sources.jar", auth)
	// The signature file and metadata are served without a signature of their own.
	f.getVerified("apache/org/apache/kafka/3.9.0/kafka-3.9.0.jar.asc", auth)
	f.getVerified("apache/org/apache/kafka/maven-metadata.xml", auth)

	for _, p := range []string{"org/apache/evil/1.0/evil-1.0.jar", "org/apache/swapped/1.0/swapped-1.0.jar", "org/apache/unsigned/1.0/unsigned-1.0.jar"} {
		f.want(f.do(http.MethodGet, "apache/"+p, auth, ""), http.StatusBadGateway, p)
		if _, err := f.env.Components.GetAsset(t.Context(), f.repo["apache"].ID, p); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("%s cached without a valid signature: %v", p, err)
		}
	}
}

// An Apache KEYS file, as projects publish it: comments and "pub" lines
// around one block per release manager. A release signed by the second
// manager verifies: every block is read, not only the first.
func TestProxyRemoteKeysFromKEYSFile(t *testing.T) {
	f := newFixture(t)
	rm := newRemote()
	first, second := newSigner(t, "first"), newSigner(t, "second")
	keys := "This file contains the PGP keys of various developers.\n\n" +
		"pub   rsa4096 2019-01-01 [SC]\nuid   First RM <first@apache.example>\n\n" + first.public +
		"\npub   rsa4096 2021-06-01 [SC]\nuid   Second RM <second@apache.example>\n\n" + second.public
	rm.set("org/apache/spark/3.5.4/spark-3.5.4.jar", "spark bytes")
	rm.set("org/apache/spark/3.5.4/spark-3.5.4.jar.asc", second.sign(t, "spark bytes"))
	f.addProxy("apache", rm, core.ProxyConfig{}, map[string]any{"remote_keys": []any{keys}})
	if got := f.getVerified("apache/org/apache/spark/3.5.4/spark-3.5.4.jar", user+":"+pass); got != "spark bytes" {
		t.Fatalf("jar signed by the second release manager = %q", got)
	}
}

func TestRemoteKeysSetting(t *testing.T) {
	fm := maven.New()
	key := newSigner(t, "k").public
	for _, c := range []struct {
		typ  core.RepoType
		keys any
		ok   bool
	}{
		{core.RepoProxy, []any{key}, true},
		{core.RepoProxy, []any{"not a key"}, false},
		// A private block beside the public one would be stored and shown.
		{core.RepoProxy, []any{key + "\n-----BEGIN PGP PRIVATE KEY BLOCK-----\nlQdGBGSECRET\n-----END PGP PRIVATE KEY BLOCK-----\n"}, false},
		{core.RepoHosted, []any{key}, false},
	} {
		r := &core.Repository{Name: "m", Format: maven.Name, Type: c.typ, Config: core.RepoConfig{Format: map[string]any{"remote_keys": c.keys}}}
		if c.typ == core.RepoProxy {
			r.Config.Proxy = &core.ProxyConfig{RemoteURL: "https://repository.apache.org/content/repositories/releases/"}
		}
		if err := fm.Validate(r); (err == nil) != c.ok {
			t.Errorf("%s %v: err %v, want ok=%v", c.typ, c.keys, err, c.ok)
		}
	}
}
