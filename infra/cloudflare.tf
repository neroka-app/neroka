data "cloudflare_zone" "neroka" {
  filter = {
    name = var.domain
  }
}

resource "cloudflare_dns_record" "bot" {
  zone_id = data.cloudflare_zone.neroka.zone_id
  name    = "bot.${var.domain}"
  type    = "A"
  content = upcloud_server.neroka.network_interface[0].ip_address
  ttl     = 300
  proxied = false # DNS only: the bot is reached directly, not through Cloudflare's proxy
  comment = "Neroka server (managed by OpenTofu)"
}
