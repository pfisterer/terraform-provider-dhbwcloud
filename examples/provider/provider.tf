terraform {
  required_providers {
    dhbwcloud = {
      source = "pfisterer/dhbwcloud"
    }
  }
}

# All values are optional and otherwise come from environment variables or ~/.config/dhbw-cloud/credentials.json.
provider "dhbwcloud" {}
