# Legt eine DNS-Zone an. Der TSIG-Schlüssel steht (sensitive) im State. tofu destroy löscht die Zone mit allen Einträgen.
resource "dhbwcloud_dns_zone" "labor" {
  name = "labor.example.org" # kleingeschrieben, ohne Punkt am Ende
}
