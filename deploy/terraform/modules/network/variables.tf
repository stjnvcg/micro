variable "name" {
  description = "Name prefix of the network resources."
  type        = string
}

variable "region" {
  description = "AWS region (used for the S3 gateway endpoint name)."
  type        = string
}

variable "cidr" {
  description = "Address range of the VPC."
  type        = string
  default     = "10.20.0.0/16"
}

variable "az_count" {
  description = "Number of availability zones. The load balancer, RDS subnet group and ElastiCache subnet group need at least two."
  type        = number
  default     = 2

  validation {
    condition     = var.az_count >= 2 && var.az_count <= 3
    error_message = "az_count must be 2 or 3."
  }
}

variable "enable_flow_logs" {
  description = "Log rejected connections of the VPC to CloudWatch."
  type        = bool
  default     = true
}

variable "service_port_min" {
  description = "Lowest port the services listen on."
  type        = number
  default     = 8090
}

variable "service_port_max" {
  description = "Highest port the services listen on."
  type        = number
  default     = 8092
}
