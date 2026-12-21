# Reads an existing zone, here the personal zone, without managing it: tofu destroy leaves the zone alone. Needs a DNS API token with write access, a read-only token gets no TSIG key.
data "dhbwcloud_dns_zone" "mine" {
  name = "alice.users.dhbw.site"
}

# The key file for nsupdate and ddclient (written with the hashicorp/local provider; the key is also in the state, so keep that private).
resource "local_sensitive_file" "tsig_key" {
  filename        = "${path.module}/out/tsig.key"
  file_permission = "0600"
  content         = <<-EOT
    key "${data.dhbwcloud_dns_zone.mine.tsig_key_name}" {
        algorithm ${data.dhbwcloud_dns_zone.mine.tsig_algorithm};
        secret "${data.dhbwcloud_dns_zone.mine.tsig_key}";
    };
  EOT
}

# ddclient keeps the AAAA record of this machine current (copy to /etc/ddclient/ddclient.conf and the key to /etc/ddclient/tsig.key). A name that ddclient updates should not also be a dhbwcloud_dns_record, or each would undo the other.
resource "local_sensitive_file" "ddclient" {
  filename        = "${path.module}/out/ddclient.conf"
  file_permission = "0600"
  content         = <<-EOT
    daemon=300
    protocol=nsupdate
    server=${data.dhbwcloud_dns_zone.mine.update_server}
    password=/etc/ddclient/tsig.key
    zone=${data.dhbwcloud_dns_zone.mine.name}
    ttl=60
    usev6=ifv6, ifv6=eth0
    laptop.${data.dhbwcloud_dns_zone.mine.name}
  EOT
}

# Credentials for certbot --dns-rfc2136 (DNS-01). certbot accepts only an IP address as server, hence update_server_address.
resource "local_sensitive_file" "certbot" {
  filename        = "${path.module}/out/rfc2136.ini"
  file_permission = "0600"
  content         = <<-EOT
    dns_rfc2136_server = ${data.dhbwcloud_dns_zone.mine.update_server_address}
    dns_rfc2136_port = ${data.dhbwcloud_dns_zone.mine.update_port}
    dns_rfc2136_name = ${data.dhbwcloud_dns_zone.mine.tsig_key_name}
    dns_rfc2136_secret = ${data.dhbwcloud_dns_zone.mine.tsig_key}
    dns_rfc2136_algorithm = ${upper(data.dhbwcloud_dns_zone.mine.tsig_algorithm)}
  EOT
}
