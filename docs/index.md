---
page_title: "dhbwcloud Provider"
subcategory: ""
description: |-
  Provider for the DHBW Cloud self-service: OpenStack credentials, projects and DNS.
---

# dhbwcloud Provider

Provider for the DHBW Cloud self-service: OpenStack credentials, projects and DNS.

The provider acts as you: it uses your personal API tokens. Minimum versions: OpenTofu 1.11 or Terraform 1.10 (the provider uses ephemeral resources, protocol 6).

The [DHBW Cloud](https://dhbw.cloud) is the self-service cloud platform for teaching and research of the [DHBW](https://www.dhbw.de) (Duale Hochschule Baden-Württemberg, Baden-Wuerttemberg Cooperative State University), a public university in Germany with several campuses across the state of Baden-Württemberg whose degree programmes combine academic study with practical phases at partner companies. dhbw.cloud describes the services and has guides for getting started.

> **Note:** The DHBW Cloud APIs and the OpenStack services are reachable only from within the DHBW: a campus or lab network, the DHBW Wi-Fi or the DHBW VPN. From anywhere else, `tofu plan` and `tofu apply` fail with connection errors (timeouts or "connection refused"); connect to the VPN first. The same applies to the VMs you create.

## Getting the API tokens

Open the portal at https://self-service.dhbw.cloud, account menu, "API & Tokens" (`/developer`). Create an OpenStack/projects token under `/cloud/tokens` (starts with `os_mgt_`) and a DNS token under `/dyndns/tokens` (starts with `dynz_token_`). The token value is shown once on creation. A read-only token can read but not create or change anything; the provider then fails with "API token is read-only".

## Credentials file

The credentials file is `~/.config/dhbw-cloud/credentials.json` (or the file named by `DHBW_CLOUD_CREDENTIALS_FILE`). Restrict it with `chmod 600`.

```json
{"os_mgt": {"url": "https://os-mgt-api.apps.dhbw.cloud", "token": "os_mgt_..."}, "dns": {"url": "https://dyndnsapi.dhbw.cloud", "token": "dynz_token_..."}}
```

The `url` values are optional; the defaults are the DHBW Cloud APIs `https://os-mgt-api.apps.dhbw.cloud` and `https://dyndnsapi.dhbw.cloud`.

## Configuration order

Each value is looked up in this order: attribute in the `provider` block, environment variable (`DHBW_CLOUD_OS_MGT_URL`, `DHBW_CLOUD_OS_MGT_TOKEN`, `DHBW_CLOUD_DNS_URL`, `DHBW_CLOUD_DNS_TOKEN`), credentials file. A missing file is not an error; a missing token only matters once a resource of the respective service is used.

## Example

```terraform
# Works only from within the DHBW (campus or lab network, DHBW Wi-Fi or DHBW VPN): the DHBW Cloud APIs and OpenStack are not reachable from elsewhere.
terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
  }
}

# All values are optional and otherwise come from environment variables or ~/.config/dhbw-cloud/credentials.json.
provider "dhbwcloud" {}
```

## Typical setup

Projects (`dhbwcloud_project`) and the infrastructure in them belong in separate stacks: the OpenStack credentials only exist once the project has been approved and set up in OpenStack, and the openstack provider needs them already when planning. The first stack requests the project and outputs its ID. The second stack passes the ID to the ephemeral resource `dhbwcloud_openstack_credentials`, configures the `openstack` provider with the short-lived credentials and creates the infrastructure (and, if wanted, DNS records). A complete example with both stacks is at [examples/full](https://github.com/pfisterer/terraform-provider-dhbwcloud/tree/main/examples/full).

In the DHBW Cloud, VMs get a public IPv6 address on the shared network `DHBWV6`; IPv4 (`DHBWv4`) is only available on request. The `default` security group allows SSH (IPv4 and IPv6) and ICMP over IPv4 only; rules for other services must use `::/0` for IPv6.

## DNS zones

Everyone has a personal zone `<name>.users.dhbw.site` (shown in the portal under DNS zones). Which further zones a person may create is decided by a server-side policy; at the DHBW Cloud, sub-zones of the personal zone (for example `lab.<name>.users.dhbw.site`) are allowed, other names are refused by the server.

To use an existing zone such as the personal one without managing it, read it with the data source `dhbwcloud_dns_zone`; `tofu destroy` leaves it alone. Both the data source and the resource give the zone's TSIG key and the nameserver for RFC 2136 updates (`update_server`, `update_server_address`, `update_port`), so a configuration can write the settings of ddclient, certbot or acme.sh, for example with `local_sensitive_file`. certbot-dns-rfc2136 accepts only an IP address as server (`update_server_address`, currently IPv4); on a VM with only IPv6 use acme.sh or ddclient with `update_server`. A name that ddclient keeps current should not also be a `dhbwcloud_dns_record`, or each would undo the other. The TSIG key is in the state (sensitive), so keep the state private.

## Limitations

- DNS records: the API supports A and AAAA only, with one value per name and type; there is one `dhbwcloud_dns_record` per name and type.
- Ephemeral OpenStack credentials must be enabled for the instance by the operator; if they are not, opening the ephemeral resource fails with a clear message.
- If a run fails (for example a failed `apply`), OpenTofu does not close the ephemeral resource, so the credentials stay valid until their TTL (`ttl_hours`, default 2 hours) has passed. The next run deletes expired credentials of earlier runs.
- Destroying an approved `dhbwcloud_project` releases it and deletes everything in it permanently.

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `dns_token` (String, Sensitive) API token of the DNS API. Environment variable DHBW_CLOUD_DNS_TOKEN or credentials file.
- `dns_url` (String) URL of the DNS API. Default https://dyndnsapi.dhbw.cloud, environment variable DHBW_CLOUD_DNS_URL.
- `os_mgt_token` (String, Sensitive) API token of the os-mgt API. Environment variable DHBW_CLOUD_OS_MGT_TOKEN or credentials file.
- `os_mgt_url` (String) URL of the os-mgt API. Default https://os-mgt-api.apps.dhbw.cloud, environment variable DHBW_CLOUD_OS_MGT_URL.
