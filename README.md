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

## OpenStack-Zugangsdaten (ephemeral)

`dhbwcloud_openstack_credentials` erzeugt zu Beginn eines Laufs eine kurzlebige Application Credential für ein Projekt und löscht sie am Ende; sie landet weder in State noch in Plan und erscheint nicht in der Projekthistorie (sonst würde jeder `plan` und `apply` zwei Einträge schreiben). Die Werte sind für den `provider "openstack"`-Block gedacht (siehe `examples/ephemeral-resources/`). Dafür muss die Administration der DHBW-Cloud-Instanz OpenStack-Zugangsdaten eingeschaltet haben (os-mgt mit `OPENSTACK_TWINS_ENABLED`); sonst bricht das Öffnen mit einer verständlichen Meldung ab.

Projekte (`dhbwcloud_project`) und die Infrastruktur darin gehören in getrennte Stacks: Die Zugangsdaten gibt es erst, wenn das Projekt genehmigt und in OpenStack eingerichtet ist, und der openstack-Provider braucht sie schon beim Planen.

Scheitert ein Lauf (etwa ein fehlgeschlagenes `tofu apply`), ruft OpenTofu das Löschen am Ende nicht auf. Die Zugangsdaten bleiben dann bis zu ihrem Ablauf (`ttl_hours`, Standard 2 Stunden) gültig. Beim nächsten Lauf löscht der Provider abgelaufene eigene Zugangsdaten, deren Name mit dem konfigurierten `name` und dem Suffix ` #` des Servers beginnt; noch gültige bleiben unberührt, damit parallele Läufe sich nicht stören. Eine kurze `ttl_hours` hält das Fenster klein.

## Beispiele

`examples/full/` enthält zwei getrennte Stacks: `projekte/` beantragt ein Projekt mit `dhbwcloud_project`, `infra/` holt ephemeral OpenStack-Zugangsdaten und legt damit eine `openstack_compute_instance_v2` an. Die Referenz je Ressource steht unter `docs/`.

## Entwicklung

```sh
make build          # baut den Provider
make test           # Unit-Tests
make testacc        # Acceptance-Tests (TF_ACC=1)
make install-local  # go install, Binary landet in ~/go/bin
make docs           # erzeugt docs/ neu (tfplugindocs aus templates/ und examples/); CI prüft, dass es keinen Diff gibt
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

## Release

Ein Tag `v*` startet `.github/workflows/release.yml`: goreleaser baut linux/darwin/windows für amd64 und arm64, erzeugt `SHA256SUMS` und signiert es mit GPG (Secrets `GPG_PRIVATE_KEY` und `PASSPHRASE`). Der öffentliche Schlüssel wird bei der Registry hinterlegt.

## Lizenz

MPL-2.0, siehe `LICENSE`.
