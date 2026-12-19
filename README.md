# terraform-provider-dhbwcloud

OpenTofu-/Terraform-Provider für den Self-Service der DHBW Cloud: OpenStack-Zugangsdaten, Projekte und DNS (Zonen und Einträge). Provider-Adresse: `registry.opentofu.org/pfisterer/dhbwcloud`, Ressourcentypen mit Präfix `dhbwcloud_`.

Mindestversionen: OpenTofu 1.11 bzw. Terraform 1.10 (der Provider nutzt ephemeral resources, Protokoll 6).

## Konfiguration

Jeder Wert wird in dieser Reihenfolge gesucht: Attribut im `provider`-Block, Umgebungsvariable, Zugangsdatei.

| Attribut | Umgebungsvariable | Standard |
| --- | --- | --- |
| `os_mgt_url` | `DHBW_CLOUD_OS_MGT_URL` | `https://os-mgt-api.apps.dhbw.cloud` |
| `os_mgt_token` (sensitiv) | `DHBW_CLOUD_OS_MGT_TOKEN` | |
| `dns_url` | `DHBW_CLOUD_DNS_URL` | `https://dyndnsapi.dhbw.cloud` |
| `dns_token` (sensitiv) | `DHBW_CLOUD_DNS_TOKEN` | |

Die Zugangsdatei ist `~/.config/dhbw-cloud/credentials.json` oder die Datei aus `DHBW_CLOUD_CREDENTIALS_FILE`:

```json
{"os_mgt": {"url": "https://os-mgt-api.apps.dhbw.cloud", "token": "os_mgt_..."}, "dns": {"url": "https://dyndnsapi.dhbw.cloud", "token": "dynz_token_..."}}
```

Fehlt eine Datei, ist das kein Fehler; ein fehlendes Token stört erst, wenn eine Ressource des jeweiligen Dienstes benutzt wird.

```hcl
terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
  }
}

provider "dhbwcloud" {}
```

## Entwicklung

```sh
make build          # baut den Provider
make test           # Unit-Tests
make testacc        # Acceptance-Tests (TF_ACC=1)
make install-local  # go install, Binary landet in ~/go/bin
```

Zum Ausprobieren ohne Registry trägst du in `~/.tofurc` (bzw. `~/.terraformrc`) einen `dev_overrides`-Block ein, der auf das Verzeichnis mit dem gebauten Binary zeigt (`go env GOBIN`, sonst `~/go/bin`):

```hcl
provider_installation {
  dev_overrides {
    "registry.opentofu.org/pfisterer/dhbwcloud" = "/Users/<name>/go/bin"
  }
  direct {}
}
```

Mit `dev_overrides` entfällt `tofu init` für diesen Provider; OpenTofu warnt dann, dass Overrides aktiv sind.

## Lizenz

MPL-2.0, siehe `LICENSE`.
