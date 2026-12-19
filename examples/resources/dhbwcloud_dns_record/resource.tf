variable "personal_zone" {
  type        = string
  description = "Your personal zone, e.g. alice.users.dhbw.site"
}

resource "dhbwcloud_dns_zone" "lab" {
  name = "lab.${var.personal_zone}"
}

# Writes an A and an AAAA record. The API only knows A and AAAA and replaces all values of the same name and type when writing; there is therefore one resource per name and type. The addresses are documentation examples.
resource "dhbwcloud_dns_record" "www" {
  zone  = dhbwcloud_dns_zone.lab.name
  name  = "www" # relative to the zone, "www.lab.alice.users.dhbw.site." or "@" for the zone itself
  type  = "A"
  value = "192.0.2.10"
  ttl   = 300
}

resource "dhbwcloud_dns_record" "www_v6" {
  zone  = dhbwcloud_dns_zone.lab.name
  name  = "www"
  type  = "AAAA"
  value = "2001:db8::10"
}
