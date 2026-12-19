# Everyone has a personal zone <name>.users.dhbw.site (shown in the portal under DNS zones). The server policy lets you create sub-zones of it; other zone names are refused.
variable "personal_zone" {
  type        = string
  description = "Your personal zone, e.g. alice.users.dhbw.site"
}

# Creates the sub-zone lab.<name>.users.dhbw.site. The TSIG key is in the state (sensitive). tofu destroy deletes the zone with all its records.
resource "dhbwcloud_dns_zone" "lab" {
  name = "lab.${var.personal_zone}" # lowercase, without a trailing dot
}
