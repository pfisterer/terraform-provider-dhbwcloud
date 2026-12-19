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
