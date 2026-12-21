variable "VERSION" {}
variable "COMMIT" {}
variable "BUILD_DATE" {}

group "default" {
  targets = ["chat", "agent"]
}

target "chat" {
  platforms = ["linux/amd64", "linux/arm64"]
  target = "chat"
  tags = ["ghcr.io/waddleby/backend:${VERSION}"]
  args = {
    VERSION = VERSION
    COMMIT = COMMIT
    BUILD_DATE = BUILD_DATE
  }
  labels = {
    "org.opencontainers.image.source" = "https://github.com/Waddleby/backend"
    "org.opencontainers.image.revision" = COMMIT
    "org.opencontainers.image.version" = VERSION
    "org.opencontainers.image.created" = BUILD_DATE
  }
}

target "agent" {
  inherits = ["chat"]
  target = "agent"
  tags = ["ghcr.io/waddleby/agent:${VERSION}"]
}
