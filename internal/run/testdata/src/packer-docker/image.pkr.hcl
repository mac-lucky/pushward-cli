packer {
  required_plugins {
    docker = {
      version = "1.1.2"
      source  = "github.com/hashicorp/docker"
    }
  }
}

source "docker" "debian" {
  image  = "debian:trixie-slim"
  commit = true
}

build {
  sources = ["source.docker.debian"]

  provisioner "shell" {
    name   = "packages"
    inline = ["echo Installing packages", "sleep 2"]
  }

  provisioner "shell" {
    name   = "harden"
    inline = ["echo Hardening SSH", "sleep 2"]
  }

  post-processor "docker-tag" {
    repository = "pwrt/debian"
    tags       = ["base"]
  }
}
