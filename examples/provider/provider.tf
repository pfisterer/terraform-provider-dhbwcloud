terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
  }
}

# Alle Werte sind optional und kommen sonst aus Umgebungsvariablen oder ~/.config/dhbw-cloud/credentials.json.
provider "dhbwcloud" {}
