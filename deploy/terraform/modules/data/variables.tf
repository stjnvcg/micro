variable "name" {
  description = "Name prefix, also the identifier of the database instance and of the cache."
  type        = string
}

variable "private_subnet_ids" {
  description = "Subnets of the database and the cache."
  type        = list(string)
}

variable "database_security_group_id" {
  type = string
}

variable "cache_security_group_id" {
  type = string
}

variable "cluster_arn" {
  description = "ECS cluster that runs the one-off database task."
  type        = string
}

variable "task_subnet_ids" {
  description = "Subnets of the one-off task (it needs to reach Secrets Manager, ECR and the CloudWatch API)."
  type        = list(string)
}

variable "task_security_group_id" {
  description = "Security group of the one-off task. It must be allowed to reach the database."
  type        = string
}

variable "postgres_version" {
  description = "Major version, or major.minor to pin."
  type        = string
  default     = "17"
}

variable "db_instance_class" {
  type    = string
  default = "db.t4g.micro"
}

variable "db_storage_gb" {
  type    = number
  default = 20
}

variable "db_multi_az" {
  description = "Standby in a second zone: doubles the price."
  type        = bool
  default     = false
}

variable "db_backup_retention_days" {
  description = "Days of automated backups (free up to the size of the database)."
  type        = number
  default     = 7
}

variable "cache_engine_version" {
  type    = string
  default = "8.0"
}

variable "cache_node_type" {
  type    = string
  default = "cache.t4g.micro"
}

variable "deletion_protection" {
  description = "Protect the database from deletion and keep a final snapshot. Turn on outside throwaway environments."
  type        = bool
  default     = false
}

variable "secret_recovery_days" {
  description = "Days a deleted secret can still be recovered (0 = delete at once, 7 to 30 otherwise)."
  type        = number
  default     = 0
}

variable "aws_profile" {
  description = "AWS CLI profile the database task is started with. Leave empty to use the ambient credentials (CI)."
  type        = string
  default     = ""
}

variable "local_exec_interpreter" {
  description = "Shell that runs the database task script. On Windows use Git Bash, for example [\"C:/Program Files/Git/bin/bash.exe\", \"-c\"]."
  type        = list(string)
  default     = ["bash", "-c"]
}
