# Creates a DNS zone. The TSIG key is in the state (sensitive). tofu destroy deletes the zone with all its records.
resource "dhbwcloud_dns_zone" "lab" {
  name = "lab.example.org" # lowercase, without a trailing dot
}
