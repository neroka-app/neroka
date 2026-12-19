data "cloudflare_zone" "neroka" {
  filter = {
    name = var.domain
  }
}

# The server is reached at the zone apex, neroka.bot.
moved {
  from = cloudflare_dns_record.bot
  to   = cloudflare_dns_record.apex
}

resource "cloudflare_dns_record" "apex" {
  zone_id = data.cloudflare_zone.neroka.zone_id
  name    = var.domain
  type    = "A"
  content = upcloud_server.neroka.network_interface[0].ip_address
  ttl     = 300
  proxied = false # DNS only: the service is reached directly, not through Cloudflare's proxy
  comment = "Neroka server (managed by OpenTofu)"
}
