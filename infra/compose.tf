# The Compose stack is managed like the server itself: OpenTofu talks to the Docker daemon
# on the server over SSH, with the local key only (no key material, no password, no registry
# credentials in this configuration or in the state).
provider "docker" {
  host     = "ssh://root@neroka.bot:22"
  ssh_opts = ["-i", pathexpand("~/.ssh/id_ed25519")]
}

resource "docker_compose" "neroka" {
  project_name = "neroka"
  config_paths = ["${path.module}/compose/docker-compose.yml"]
  env_files    = ["${path.module}/compose/.env"] # the application's NEROKA_* variables, git-ignored
  wait         = true                            # return only once the services run and are healthy
}
