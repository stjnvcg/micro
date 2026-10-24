variable "name" {
  description = "Name of the service, of its task family and of its roles."
  type        = string
}

variable "cluster_arn" {
  type = string
}

variable "image" {
  description = "Image of the first task definition. The deployment pipeline replaces it on every release."
  type        = string
}

variable "port" {
  description = "Port the service listens on, or null for a service that serves nothing (a pure consumer)."
  type        = number
  default     = null
}

variable "cpu" {
  description = "Fargate CPU units. 256 is the smallest size."
  type        = number
  default     = 256
}

variable "memory" {
  description = "Fargate memory in MiB. 512 is the smallest size for 256 CPU units."
  type        = number
  default     = 512
}

variable "environment" {
  description = "Plain environment variables."
  type        = map(string)
  default     = {}
}

variable "secrets" {
  description = "Environment variables filled from Secrets Manager: name => ARN, optionally followed by :json-key::"
  type        = map(string)
  default     = {}
}

variable "secret_arns" {
  description = "Secrets the execution role may read (whole secret ARNs, without the json-key suffix)."
  type        = list(string)
  default     = []
}

variable "task_policy_json" {
  description = "IAM policy document (JSON) for what the application itself calls."
  type        = string
}

variable "subnet_ids" {
  type = list(string)
}

variable "security_group_id" {
  type = string
}

# Whether the service sits behind the load balancer is a separate flag, not "target_group_arn is null":
# the ARN is only known after apply, and Terraform cannot decide how many resources to plan from an
# unknown value.
variable "load_balanced" {
  description = "Register the service with the target group below."
  type        = bool
  default     = false
}

variable "target_group_arn" {
  description = "Load balancer target group. Needed when load_balanced is true."
  type        = string
  default     = null
}

variable "initial_desired_count" {
  description = "Tasks at creation. Zero until the first image is deployed: ECR starts out empty. The pipeline starts the service."
  type        = number
  default     = 0
}

variable "use_spot" {
  description = "Run on Fargate Spot."
  type        = bool
  default     = false
}

variable "log_retention_days" {
  type    = number
  default = 14
}
