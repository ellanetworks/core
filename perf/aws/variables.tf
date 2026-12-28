variable "region" {
  type    = string
  default = "us-east-1"
}

variable "availability_zone" {
  type    = string
  default = "us-east-1a"
}

variable "ella_instance_type" {
  type    = string
  default = "c7gn.16xlarge"
}

variable "ella_ena_queues" {
  type    = number
  default = null
}

variable "ella_arch" {
  type    = string
  default = "arm64"
}

variable "trex_instance_type" {
  type    = string
  default = "c6in.24xlarge"
}

variable "trex_count" {
  type    = number
  default = 3
}

variable "gnbs" {
  type    = number
  default = 32
}

variable "trex_spot" {
  type    = bool
  default = false
}

variable "placement_group" {
  type    = bool
  default = true
}

variable "name_prefix" {
  type    = string
  default = "perf"
}

variable "ssh_user" {
  type    = string
  default = "ubuntu"
}

variable "ssh_public_key" {
  type = string
}

variable "ssh_cidr" {
  type = string
}

variable "trex_ena_queues" {
  type    = number
  default = null
}
