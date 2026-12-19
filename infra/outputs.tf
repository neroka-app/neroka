output "public_ipv4" {
  description = "Public IPv4 address of the server."
  value       = upcloud_server.neroka.network_interface[0].ip_address
}

output "hostname" {
  description = "Hostname of the server."
  value       = upcloud_server.neroka.hostname
}

output "ssh_command" {
  description = "Logs in to the server as root with the private key matching public_ssh_key."
  value       = "ssh root@${upcloud_server.neroka.network_interface[0].ip_address}"
}
