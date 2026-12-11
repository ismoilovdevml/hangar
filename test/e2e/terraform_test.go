//go:build e2e

package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Terraform and OpenTofu acceptance (docs/guides/terraform.md): a hosted
// repository holding a module and a provider, a proxy of
// registry.terraform.io and a group of both; terraform init and tofu init
// install the module through the module registry protocol (service
// discovery at the host root, <repo>__<namespace> addresses) and both
// providers through the network mirror, with a token from the CLI
// configuration.
//
// Terraform speaks only HTTPS to registries and mirrors, so the test puts
// a TLS reverse proxy for "localhost" in front of Hangar and hands its
// certificate to the clients (SSL_CERT_FILE).
//
// Needs HANGAR_E2E_URL, HANGAR_E2E_TOKEN, terraform and/or tofu, and
// internet access for the proxy (hashicorp/random).
func TestTerraform(t *testing.T) {
	base := baseURL(t)
	token := requireEnv(t, "HANGAR_E2E_TOKEN")
	var clients []string
	for _, c := range []string{"terraform", "tofu"} {
		if _, err := exec.LookPath(c); err == nil {
			clients = append(clients, c)
		} else {
			missingTool(t, c)
		}
	}
	if len(clients) == 0 {
		unavailable(t, "neither terraform nor tofu is installed")
	}
	store := os.Getenv("HANGAR_E2E_BLOB_STORE")
	if store == "" {
		store = "default"
	}
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	suffix := hex.EncodeToString(rb[:])
	hosted, proxy, tofuProxy, group := "tf-e2e-hosted-"+suffix, "tf-e2e-proxy-"+suffix, "tf-e2e-tofu-"+suffix, "tf-e2e-group-"+suffix
	nugetCreateRepo(t, base, token, map[string]any{"name": hosted, "format": "terraform", "type": "hosted", "blob_store": store})
	nugetCreateRepo(t, base, token, map[string]any{"name": proxy, "format": "terraform", "type": "proxy", "blob_store": store,
		"config": map[string]any{"proxy": map[string]any{"remote_url": "https://registry.terraform.io", "metadata_ttl": "1h"}}})
	nugetCreateRepo(t, base, token, map[string]any{"name": tofuProxy, "format": "terraform", "type": "proxy", "blob_store": store,
		"config": map[string]any{"proxy": map[string]any{"remote_url": "https://registry.opentofu.org", "metadata_ttl": "1h"}}})
	nugetCreateRepo(t, base, token, map[string]any{"name": group, "format": "terraform", "type": "group",
		"config": map[string]any{"group": map[string]any{"members": []string{hosted, proxy, tofuProxy}}}})

	// A module and a provider in the hosted repository, as a CI job would
	// publish them.
	put := func(path string, body []byte) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, base+"/repository/"+hosted+"/"+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		msg, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", path, resp.StatusCode, msg)
		}
	}
	put("v1/modules/acme/labels/null/1.0.0", tarGz(t, map[string]string{
		"main.tf":   "variable \"name\" { default = \"e2e\" }\noutput \"label\" { value = \"label-${var.name}\" }\n",
		"README.md": "# labels\n",
	}))
	put("providers/registry.acme.io/acme/widget/1.0.0/terraform-provider-widget_1.0.0_linux_amd64.zip",
		zipOf(t, "terraform-provider-widget_v1.0.0", "#!/bin/sh\nexit 1\n"))

	tlsURL, certFile := tlsFrontend(t, base)
	host := strings.TrimPrefix(tlsURL, "https://")
	// Module addresses need a hostname with a dot. The host block stands in
	// for the DNS name and points service discovery at the TLS frontend;
	// the discovery document itself is checked first.
	const moduleHost = "hangar.e2e.test"
	pemBytes, _ := os.ReadFile(certFile)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	tc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	if resp, err := tc.Get(tlsURL + "/.well-known/terraform.json"); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("service discovery: %v %v", resp, err)
	} else {
		_ = resp.Body.Close()
	}
	cliConfig := fmt.Sprintf(`credentials %q {
  token = %q
}
credentials %q {
  token = %q
}
host %q {
  services = {
    "modules.v1" = "%s/terraform/modules/v1/"
  }
}
provider_installation {
  network_mirror {
    url = "%s/repository/%s/providers/"
  }
}
`, host, token, moduleHost, token, moduleHost, tlsURL, tlsURL, group)
	config := fmt.Sprintf(`terraform {
  required_providers {
    random = { source = "hashicorp/random", version = "3.6.3" }
    widget = { source = "registry.acme.io/acme/widget", version = "1.0.0" }
  }
}
module "labels" {
  source  = "%s/%s__acme/labels/null"
  version = "~> 1.0"
}
`, moduleHost, hosted)

	for _, client := range clients {
		t.Run(client, func(t *testing.T) {
			dir := t.TempDir()
			rc := filepath.Join(dir, "cli.tfrc")
			if err := os.WriteFile(rc, []byte(cliConfig), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(config), 0o644); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, client, "init", "-input=false", "-no-color")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+rc, "SSL_CERT_FILE="+certFile,
				"TF_PLUGIN_CACHE_DIR=", "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s init: %v\n%s", client, err, out)
			}
			// The module came through the registry protocol.
			if _, err := os.Stat(filepath.Join(dir, ".terraform", "modules", "labels", "main.tf")); err != nil {
				t.Errorf("module not installed: %v\n%s", err, out)
			}
			// Both providers came through the mirror (verified against its
			// zh: hashes; the lock file records the h1: hash of what was
			// installed). "hashicorp/random" is registry.terraform.io's for
			// terraform and registry.opentofu.org's for tofu.
			lock, err := os.ReadFile(filepath.Join(dir, ".terraform.lock.hcl"))
			if err != nil {
				t.Fatal(err)
			}
			registry := "registry.terraform.io"
			if client == "tofu" {
				registry = "registry.opentofu.org"
			}
			if !bytes.Contains(out, []byte("verified checksum")) && client == "tofu" {
				t.Errorf("tofu did not verify the mirror's checksums:\n%s", out)
			}
			for _, want := range []string{`"` + registry + `/hashicorp/random"`, `"registry.acme.io/acme/widget"`, `"h1:`} {
				if !bytes.Contains(lock, []byte(want)) {
					t.Errorf("lock file lacks %s:\n%s", want, lock)
				}
			}
		})
	}
}

// tlsFrontend serves https://localhost:<port> in front of base with a
// certificate made for the test, written to the returned PEM file.
func tlsFrontend(t *testing.T, base string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, _ := x509.MarshalECPrivateKey(key)
	pair, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(t.TempDir(), "localhost.pem")
	if err := os.WriteFile(certFile, certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse(base)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: httputil.NewSingleHostReverseProxy(target), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return "https://localhost:" + port, certFile
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(tw, body)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func zipOf(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, ExternalAttrs: 0o755 << 16})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, body)
	_ = zw.Close()
	return buf.Bytes()
}
