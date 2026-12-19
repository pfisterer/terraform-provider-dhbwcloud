package provider

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func fileOf(path, content string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if p != path {
			return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
		}
		return []byte(content), nil
	}
}

func noFile(string) ([]byte, error) { return nil, fs.ErrNotExist }

const credFile = `{"os_mgt": {"url": "https://file-os", "token": "os_mgt_file"}, "dns": {"url": "https://file-dns", "token": "dynz_token_file"}}`

func TestLoadConfigDefaults(t *testing.T) {
	got, err := LoadConfig(ProviderModel{}, envOf(nil), noFile)
	if err != nil {
		t.Fatal(err)
	}
	want := ResolvedConfig{OSMgtURL: "https://os-mgt-api.apps.dhbw.cloud", DNSURL: "https://dyndnsapi.dhbw.cloud"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadConfigAttributeBeatsEnvBeatsFile(t *testing.T) {
	env := envOf(map[string]string{
		"HOME":                    "/home/u",
		"DHBW_CLOUD_OS_MGT_TOKEN": "os_mgt_env",
		"DHBW_CLOUD_DNS_TOKEN":    "dynz_token_env",
		"DHBW_CLOUD_OS_MGT_URL":   "https://env-os",
		"DHBW_CLOUD_DNS_URL":      "https://env-dns",
	})
	read := fileOf("/home/u/.config/dhbw-cloud/credentials.json", credFile)

	// Attribute wins over env and file.
	got, err := LoadConfig(ProviderModel{
		OSMgtToken: types.StringValue("os_mgt_attr"), DNSToken: types.StringValue("dynz_token_attr"),
		OSMgtURL: types.StringValue("https://attr-os"), DNSURL: types.StringValue("https://attr-dns"),
	}, env, read)
	if err != nil {
		t.Fatal(err)
	}
	want := ResolvedConfig{OSMgtURL: "https://attr-os", OSMgtToken: "os_mgt_attr", DNSURL: "https://attr-dns", DNSToken: "dynz_token_attr"}
	if got != want {
		t.Fatalf("attr: got %+v, want %+v", got, want)
	}

	// Env wins over file.
	got, err = LoadConfig(ProviderModel{}, env, read)
	if err != nil {
		t.Fatal(err)
	}
	want = ResolvedConfig{OSMgtURL: "https://env-os", OSMgtToken: "os_mgt_env", DNSURL: "https://env-dns", DNSToken: "dynz_token_env"}
	if got != want {
		t.Fatalf("env: got %+v, want %+v", got, want)
	}

	// File alone.
	got, err = LoadConfig(ProviderModel{}, envOf(map[string]string{"HOME": "/home/u"}), read)
	if err != nil {
		t.Fatal(err)
	}
	want = ResolvedConfig{OSMgtURL: "https://file-os", OSMgtToken: "os_mgt_file", DNSURL: "https://file-dns", DNSToken: "dynz_token_file"}
	if got != want {
		t.Fatalf("file: got %+v, want %+v", got, want)
	}
}

func TestLoadConfigPartialFileMixesSources(t *testing.T) {
	read := fileOf("/h/.config/dhbw-cloud/credentials.json", `{"dns": {"token": "dynz_token_file"}}`)
	got, err := LoadConfig(ProviderModel{OSMgtToken: types.StringValue("os_mgt_attr")}, envOf(map[string]string{"HOME": "/h"}), read)
	if err != nil {
		t.Fatal(err)
	}
	if got.OSMgtToken != "os_mgt_attr" || got.DNSToken != "dynz_token_file" || got.DNSURL != "https://dyndnsapi.dhbw.cloud" {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadConfigMissingFileIsNoError(t *testing.T) {
	got, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"HOME": "/h"}), noFile)
	if err != nil || got.OSMgtToken != "" || got.DNSToken != "" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestLoadConfigBrokenFileNamesPath(t *testing.T) {
	_, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"DHBW_CLOUD_CREDENTIALS_FILE": "/x/c.json"}), fileOf("/x/c.json", "{not json"))
	if err == nil || !strings.Contains(err.Error(), "/x/c.json") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadConfigUnreadableFileIsError(t *testing.T) {
	read := func(string) ([]byte, error) { return nil, errors.New("permission denied") }
	_, err := LoadConfig(ProviderModel{}, envOf(map[string]string{"HOME": "/h"}), read)
	if err == nil || !strings.Contains(err.Error(), "/h/.config/dhbw-cloud/credentials.json") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadConfigResolvesTilde(t *testing.T) {
	env := envOf(map[string]string{"HOME": "/home/u", "DHBW_CLOUD_CREDENTIALS_FILE": "~/creds/c.json"})
	got, err := LoadConfig(ProviderModel{}, env, fileOf("/home/u/creds/c.json", credFile))
	if err != nil {
		t.Fatal(err)
	}
	if got.OSMgtToken != "os_mgt_file" {
		t.Fatalf("got %+v", got)
	}
}

func TestNewClientsMissingTokenSetsErrOnlyForThatService(t *testing.T) {
	c := NewClients(ResolvedConfig{OSMgtURL: "https://a", OSMgtToken: "os_mgt_x", DNSURL: "https://b"})
	if c.OSMgtErr != nil || c.OSMgt == nil {
		t.Fatalf("os-mgt: %v %v", c.OSMgt, c.OSMgtErr)
	}
	if c.DNS != nil || c.DNSErr == nil {
		t.Fatalf("dns: %v %v", c.DNS, c.DNSErr)
	}
	for _, want := range []string{"dns_token", "DHBW_CLOUD_DNS_TOKEN", "credentials.json"} {
		if !strings.Contains(c.DNSErr.Error(), want) {
			t.Errorf("DNSErr %q lacks %q", c.DNSErr, want)
		}
	}
	c = NewClients(ResolvedConfig{OSMgtURL: "https://a", DNSURL: "https://b", DNSToken: "dynz_token_x"})
	if c.OSMgtErr == nil || !strings.Contains(c.OSMgtErr.Error(), "DHBW_CLOUD_OS_MGT_TOKEN") || c.DNSErr != nil {
		t.Fatalf("%v %v", c.OSMgtErr, c.DNSErr)
	}
}
