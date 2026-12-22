variable "VERSION" {}
variable "COMMIT" {}
variable "BUILD_DATE" {}

# Image tags use the chart's version format, 1.2.3 for the Git tag v1.2.3.
function "tag" {
  params = [name]
  result = "ghcr.io/waddleby/${name}:${trimprefix(VERSION, "v")}"
}

group "default" {
  targets = ["chat", "agent"]
}

target "chat" {
  platforms = ["linux/amd64", "linux/arm64"]
  target = "chat"
  tags = [tag("backend")]
  args = {
    VERSION = VERSION
    COMMIT = COMMIT
    BUILD_DATE = BUILD_DATE
  }
  labels = {
    "org.opencontainers.image.title" = "Waddleby backend"
    "org.opencontainers.image.licenses" = "Apache-2.0"
    "org.opencontainers.image.url" = "https://waddleby.app/"
    "org.opencontainers.image.source" = "https://github.com/Waddleby/backend"
    "org.opencontainers.image.revision" = COMMIT
    "org.opencontainers.image.version" = VERSION
    "org.opencontainers.image.created" = BUILD_DATE
  }
}

target "agent" {
  inherits = ["chat"]
  target = "agent"
  labels = {
    "org.opencontainers.image.title" = "Waddleby agent"
  }
  tags = [tag("agent")]
}
