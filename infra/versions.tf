terraform {
  required_version = ">= 1.8"

  required_providers {
    upcloud = {
      source  = "UpCloudLtd/upcloud"
      version = "5.50.1"
    }
    cloudflare = {
      source  = "cloudflare/cloudflare"
      version = "5.30.0"
    }
  }
}
