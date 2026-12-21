# Changelog

All notable changes to this provider are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), versions follow [Semantic Versioning](https://semver.org/).

## [0.2.0] - 2026-12-21

### Added

- Data source `dhbwcloud_dns_zone`: reads an existing zone, such as the personal zone, with its TSIG key, without managing it (`tofu destroy` leaves it alone). Without write access the key is null and a warning says why.
- `update_server`, `update_server_address` and `update_port` on the data source and the resource `dhbwcloud_dns_zone`: the nameserver for RFC 2136 updates as the DNS API's `/config.json` states it, so ddclient, nsupdate, acme.sh and certbot-dns-rfc2136 (which accepts only an IP address) can be configured from OpenTofu. If `/config.json` cannot be read, they stay null with a warning.
- Example that writes the TSIG key file, `ddclient.conf` and certbot's `rfc2136.ini` from the personal zone.

## [0.1.3] - 2026-12-19

### Added

- README and registry documentation introduce the DHBW Cloud for readers from outside, with links to https://dhbw.cloud and https://www.dhbw.de.

### Fixed

- GitHub release notes are taken from this changelog again (the goreleaser changelog was disabled, which dropped them).

## [0.1.2] - 2026-12-19

### Added

- Quick start in the README and a complete getting-started guide in the registry documentation: getting the API tokens from the portal, `credentials.json`, configuration order, typical two-stack setup and limitations.
- `import.sh` examples, so the registry documentation shows an Import section for `dhbwcloud_project`, `dhbwcloud_dns_zone` and `dhbwcloud_dns_record`.
- `examples/full/README.md` with the order of the stacks and `terraform.tfvars.example` files for both stacks.
- This changelog; the GitHub release notes are taken from it.
- A prominent note in the README, the registry documentation and the examples that the provider only works from within the DHBW (campus or lab network, Wi-Fi, VPN).

### Changed

- The examples use the DHBW Cloud as it is: image `Ubuntu 24.04` looked up by a data source, flavor `gp1.small`, the shared IPv6 network `DHBWV6`, an SSH key pair, a security group with an IPv6 rule, and DNS names below the personal zone `<name>.users.dhbw.site`.
- CI uses current major versions of all actions.

## [0.1.1] - 2026-12-19

### Changed

- The repository is in English: README, documentation templates, examples, schema descriptions, diagnostics, error messages, comments and tests.

## [0.1.0] - 2026-12-19

### Added

- Initial release: resources `dhbwcloud_project`, `dhbwcloud_dns_zone` and `dhbwcloud_dns_record`, data sources `dhbwcloud_project` and `dhbwcloud_projects`, and the ephemeral resource `dhbwcloud_openstack_credentials`.
- Signed releases for the OpenTofu and Terraform registries.
