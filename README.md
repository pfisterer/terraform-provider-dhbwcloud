# terraform-provider-dhbwcloud

[![OpenTofu Registry](https://img.shields.io/badge/OpenTofu%20Registry-pfisterer%2Fdhbwcloud-blue)](https://search.opentofu.org/provider/pfisterer/dhbwcloud)
[![Latest release](https://img.shields.io/github/v/release/pfisterer/terraform-provider-dhbwcloud)](https://github.com/pfisterer/terraform-provider-dhbwcloud/releases/latest)
[![test](https://github.com/pfisterer/terraform-provider-dhbwcloud/actions/workflows/test.yml/badge.svg)](https://github.com/pfisterer/terraform-provider-dhbwcloud/actions/workflows/test.yml)

OpenTofu/Terraform provider for the DHBW Cloud self-service: projects, OpenStack credentials and DNS (zones and records). Provider address: `registry.opentofu.org/pfisterer/dhbwcloud`, resource types prefixed with `dhbwcloud_`. The provider acts as you: it uses your personal API tokens.

Minimum versions: OpenTofu 1.11 or Terraform 1.10 (the provider uses ephemeral resources, protocol 6).

The [DHBW Cloud](https://dhbw.cloud) is the self-service cloud platform for teaching and research of the [DHBW](https://www.dhbw.de) (Duale Hochschule Baden-Württemberg, Baden-Wuerttemberg Cooperative State University), a public university in Germany with several campuses across the state of Baden-Württemberg whose degree programmes combine academic study with practical phases at partner companies. dhbw.cloud describes the services and has guides for getting started.

> **Note:** The DHBW Cloud APIs and the OpenStack services are reachable only from within the DHBW: a campus or lab network, the DHBW Wi-Fi or the DHBW VPN. From anywhere else, `tofu plan` and `tofu apply` fail with connection errors (timeouts or "connection refused"); connect to the VPN first. The same applies to the VMs you create.

## Quick start

1. Open the portal at https://self-service.dhbw.cloud, account menu, "API & Tokens" (`/developer`). Create an OpenStack/projects token under `/cloud/tokens` (starts with `os_mgt_`) and a DNS token under `/dyndns/tokens` (starts with `dynz_token_`). The token value is shown once on creation. A read-only token can read but not create or change anything (the provider then says "API token is read-only").
2. Store them in `~/.config/dhbw-cloud/credentials.json` and restrict the file:

   ```sh
   mkdir -p ~/.config/dhbw-cloud
   cat > ~/.config/dhbw-cloud/credentials.json <<'EOF'
   {"os_mgt": {"token": "os_mgt_..."}, "dns": {"token": "dynz_token_..."}}
   EOF
   chmod 600 ~/.config/dhbw-cloud/credentials.json
   ```

3. Write a minimal configuration. The API URLs default to `https://os-mgt-api.apps.dhbw.cloud` and `https://dyndnsapi.dhbw.cloud`.

   ```hcl
   terraform {
     required_providers {
       dhbwcloud = {
         source = "pfisterer/dhbwcloud"
       }
     }
   }

   provider "dhbwcloud" {}

   data "dhbwcloud_projects" "all" {}
   ```

4. Run `tofu init` and `tofu plan`.

For a complete setup (project, VM, DNS name) see [examples/full](examples/full).

## Resources and data sources

| Name | Kind | Documentation | Example |
| --- | --- | --- | --- |
| `dhbwcloud_project` | resource | [docs](docs/resources/project.md) | [resource.tf](examples/resources/dhbwcloud_project/resource.tf) |
| `dhbwcloud_dns_zone` | resource | [docs](docs/resources/dns_zone.md) | [resource.tf](examples/resources/dhbwcloud_dns_zone/resource.tf) |
| `dhbwcloud_dns_record` | resource | [docs](docs/resources/dns_record.md) | [resource.tf](examples/resources/dhbwcloud_dns_record/resource.tf) |
| `dhbwcloud_project` | data source | [docs](docs/data-sources/project.md) | [data-source.tf](examples/data-sources/dhbwcloud_project/data-source.tf) |
| `dhbwcloud_dns_zone` | data source | [docs](docs/data-sources/dns_zone.md) | [data-source.tf](examples/data-sources/dhbwcloud_dns_zone/data-source.tf) |
| `dhbwcloud_projects` | data source | [docs](docs/data-sources/projects.md) | [data-source.tf](examples/data-sources/dhbwcloud_projects/data-source.tf) |
| `dhbwcloud_openstack_credentials` | ephemeral resource | [docs](docs/ephemeral-resources/openstack_credentials.md) | [ephemeral-resource.tf](examples/ephemeral-resources/dhbwcloud_openstack_credentials/ephemeral-resource.tf) |

DNS: everyone has a personal zone `<name>.users.dhbw.site` (portal, DNS zones); the server policy decides which further zones may be created (sub-zones of the personal zone are allowed). The API supports A and AAAA records only, one value per name and type.

To use an existing zone such as the personal one without managing it, read it with the data source `dhbwcloud_dns_zone`; `tofu destroy` leaves it alone. Both the data source and the resource give the zone's TSIG key and the nameserver for RFC 2136 updates (`update_server`, `update_server_address`, `update_port`), so a configuration can write the settings of ddclient, certbot or acme.sh, for example with `local_sensitive_file`. certbot-dns-rfc2136 accepts only an IP address as server (`update_server_address`, currently IPv4); on a VM with only IPv6 use acme.sh or ddclient with `update_server`. A name that ddclient keeps current should not also be a `dhbwcloud_dns_record`, or each would undo the other. The TSIG key is in the state (sensitive), so keep the state private.

## Configuration

Each value is looked up in this order: attribute in the `provider` block, environment variable, credentials file.

| Attribute | Environment variable | Default |
| --- | --- | --- |
| `os_mgt_url` | `DHBW_CLOUD_OS_MGT_URL` | `https://os-mgt-api.apps.dhbw.cloud` |
| `os_mgt_token` (sensitive) | `DHBW_CLOUD_OS_MGT_TOKEN` | |
| `dns_url` | `DHBW_CLOUD_DNS_URL` | `https://dyndnsapi.dhbw.cloud` |
| `dns_token` (sensitive) | `DHBW_CLOUD_DNS_TOKEN` | |

The credentials file is `~/.config/dhbw-cloud/credentials.json` or the file named by `DHBW_CLOUD_CREDENTIALS_FILE`:

```json
{"os_mgt": {"url": "https://os-mgt-api.apps.dhbw.cloud", "token": "os_mgt_..."}, "dns": {"url": "https://dyndnsapi.dhbw.cloud", "token": "dynz_token_..."}}
```

A missing file is not an error; a missing token only matters once a resource of the respective service is used. Keep the file private (`chmod 600`); the tokens are personal.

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

## OpenStack credentials (ephemeral)

`dhbwcloud_openstack_credentials` creates a short-lived application credential for a project at the start of a run and deletes it at the end; it ends up in neither state nor plan and does not appear in the project history (otherwise every `plan` and `apply` would write two entries). The values are meant for the `provider "openstack"` block (see `examples/ephemeral-resources/`). This requires the operator to have enabled OpenStack credentials (os-mgt with `OPENSTACK_TWINS_ENABLED`) for the instance; if not, opening fails with a clear message.

Projects (`dhbwcloud_project`) and the infrastructure in them belong in separate stacks: the credentials only exist once the project has been approved and set up in OpenStack, and the openstack provider needs them already when planning.

If a run fails (for example a failed `tofu apply`), OpenTofu does not call the delete at the end. The credentials then stay valid until they expire (`ttl_hours`, default 2 hours). During the next run the provider deletes expired credentials of its own whose name begins with the configured `name` and the server's suffix ` #`; credentials that are still valid are left untouched so that parallel runs do not disturb each other. A short `ttl_hours` keeps the window small.

## Examples

[`examples/full/`](examples/full) contains two separate stacks: `projects/` requests a project with `dhbwcloud_project`, `infra/` fetches ephemeral OpenStack credentials and creates a key pair, a security group, a VM on `DHBWV6` and an AAAA record for it; see its [README](examples/full/README.md). The reference for each resource is under [`docs/`](docs).

## Development

```sh
make build          # builds the provider
make test           # unit tests
make testacc        # acceptance tests (TF_ACC=1)
make install-local  # go install, the binary ends up in ~/go/bin
make docs           # regenerates docs/ (tfplugindocs from templates/ and examples/); CI checks that there is no diff
```

To try the provider without the registry, add a `dev_overrides` block to `~/.tofurc` (or `~/.terraformrc`) that points to the directory with the built binary (`go env GOBIN`, otherwise `~/go/bin`):

```hcl
provider_installation {
  dev_overrides {
    "registry.opentofu.org/pfisterer/dhbwcloud" = "/Users/<name>/go/bin"
  }
  direct {}
}
```

With `dev_overrides`, `tofu init` is not needed for this provider; OpenTofu then warns that overrides are active.

## Release

A tag `v*` starts `.github/workflows/release.yml`: goreleaser builds linux/darwin/windows for amd64 and arm64, creates `SHA256SUMS` and signs it with GPG (secrets `GPG_PRIVATE_KEY` and `PASSPHRASE`). The public key is registered with the registry. The GitHub release notes are the section of the tagged version in `CHANGELOG.md`, so add that section before tagging.

## License

MPL-2.0, see [LICENSE](LICENSE). Changes are listed in [CHANGELOG.md](CHANGELOG.md).
