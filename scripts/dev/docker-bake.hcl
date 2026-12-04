variable "VELVET_DEV_IMAGE" {}

target "media" {
  context = "apps/server"
  target  = "velvet-base"
}

target "check" {
  context = "scripts/dev"
  contexts = {
    velvet_media = "target:media"
  }
  tags = [VELVET_DEV_IMAGE]
}
