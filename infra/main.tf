# Credentials come from the environment only (never from code, variables or the state):
#   UPCLOUD_TOKEN         bearer token for api.upcloud.com (or UPCLOUD_USERNAME + UPCLOUD_PASSWORD)
#   CLOUDFLARE_API_TOKEN  token allowed to read the zone and edit its DNS records
provider "upcloud" {}

provider "cloudflare" {}

# The OS template, looked up by title. Its own size is the smallest system storage it allows.
data "upcloud_storage" "template" {
  type        = "template"
  access_type = "public"
  title       = var.template
}

resource "upcloud_server" "neroka" {
  zone      = var.zone
  plan      = var.plan
  hostname  = var.hostname
  title     = var.hostname
  metadata  = true # cloud-init reads its input from the metadata service
  user_data = file("${path.module}/cloudinit.yaml")

  template {
    storage = data.upcloud_storage.template.id
    size    = data.upcloud_storage.template.size
    tier    = "standard" # the storage tier Starter plans include
  }

  login {
    user              = "root"
    keys              = [trimspace(var.public_ssh_key)]
    create_password   = false # key-only access, so no password ends up in the state
    password_delivery = "none"
  }

  network_interface {
    type              = "public"
    ip_address_family = "IPv4"
  }
}
