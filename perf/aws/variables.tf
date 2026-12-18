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
  default = "c6in.16xlarge"
}

variable "trex_instance_type" {
  type    = string
  default = "c6in.16xlarge"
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
