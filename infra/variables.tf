variable "zone" {
  description = "UpCloud zone the server runs in."
  type        = string
  default     = "us-nyc1"
}

variable "plan" {
  description = "UpCloud plan for the server. Change this one value to scale up or down; the rest follows the plan."
  type        = string
  default     = "STARTER-1xCPU-1GB"

  validation {
    condition     = startswith(var.plan, "STARTER-")
    error_message = "Only UpCloud Starter plans may be used (their names start with STARTER-)."
  }
}

variable "hostname" {
  description = "Hostname and title of the server."
  type        = string
  default     = "neroka-1"
}

variable "template" {
  description = "UpCloud template (title or UUID) used for the system storage."
  type        = string
  default     = "Debian GNU/Linux 13 (Trixie)"
}

variable "public_ssh_key" {
  description = "Public SSH key (OpenSSH format, one line) authorised for root on the server. UpCloud has no account-level key store the provider can read, so the key is passed here."
  type        = string
  default     = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPiujhXTk0TQkIZEqc82e45EYTzkXWauUWxNnWvT66pV neroka@neroka-SER"
}

variable "domain" {
  description = "Cloudflare zone that holds the server's DNS record (bot.<domain>)."
  type        = string
  default     = "neroka.bot"
}
