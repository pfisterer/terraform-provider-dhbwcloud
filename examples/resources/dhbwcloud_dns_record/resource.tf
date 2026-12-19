# Schreibt einen A- und einen AAAA-Eintrag. Die API kennt nur A und AAAA und ersetzt beim Schreiben alle Werte desselben Namens und Typs; pro Name und Typ gibt es deshalb eine Ressource.
resource "dhbwcloud_dns_record" "www" {
  zone  = dhbwcloud_dns_zone.labor.name
  name  = "www" # relativ zur Zone, "www.labor.example.org." oder "@" für die Zone selbst
  type  = "A"
  value = "192.0.2.10"
  ttl   = 300
}

resource "dhbwcloud_dns_record" "www_v6" {
  zone  = dhbwcloud_dns_zone.labor.name
  name  = "www"
  type  = "AAAA"
  value = "2001:db8::10"
}

# Import: tofu import dhbwcloud_dns_record.www labor.example.org/www/A/192.0.2.10
