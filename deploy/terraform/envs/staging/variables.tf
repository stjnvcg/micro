variable "aws_region" {
  description = "Region of everything. A project of the new AWS experience is tied to one region."
  type        = string
  default     = "eu-north-1"
}

variable "aws_profile" {
  description = "AWS CLI profile. Leave empty to use the ambient credentials (CI)."
  type        = string
  default     = ""
}

variable "environment" {
  type    = string
  default = "staging"
}

variable "alert_email" {
  description = "Receives budget warnings and alarms (dead-letter queues, API errors). AWS sends a confirmation mail first."
  type        = string
}

variable "monthly_budget_usd" {
  description = "Monthly cost at which the warnings fire (50% and 80% of it as it happens, 100% as forecast)."
  type        = number
  default     = 60
}

variable "github_repository" {
  description = "Repository that may deploy, as owner/name."
  type        = string
}

variable "github_environment" {
  description = "GitHub environment whose jobs may deploy."
  type        = string
  default     = "staging"
}

variable "create_github_oidc_provider" {
  description = "Create the GitHub identity provider of the account. Set false if the account already has one."
  type        = bool
  default     = true
}

# --- cost and safety switches ---------------------------------------------------------------
variable "use_fargate_spot" {
  description = "Run the services on Fargate Spot (about 70% cheaper, may be interrupted). Fine for staging."
  type        = bool
  default     = true
}

variable "deletion_protection" {
  description = "Protect the database and the user pool from deletion and keep a final snapshot. Turn on for anything that holds real data."
  type        = bool
  default     = false
}

variable "force_delete_repositories" {
  description = "Allow destroying image repositories that still hold images."
  type        = bool
  default     = true
}

# --- the public API ---------------------------------------------------------------------------
variable "expose_inventory_api" {
  description = "Publish the stock management routes through the public API. They stay behind a token with an inventory scope and the admin group (or a service account). Without them stock can only be managed from inside the VPC."
  type        = bool
  default     = true
}

variable "throttling_rate_limit" {
  description = "Requests per second the public API accepts."
  type        = number
  default     = 50
}

variable "throttling_burst_limit" {
  type    = number
  default = 100
}

# --- sign-in ------------------------------------------------------------------------------------
variable "web_callback_urls" {
  description = "Redirect URLs of the web app after sign-in. HTTPS, or http://localhost for development."
  type        = list(string)
  default     = ["http://localhost:3000/callback"]
}

variable "web_logout_urls" {
  type    = list(string)
  default = ["http://localhost:3000/"]
}

variable "mobile_callback_urls" {
  type    = list(string)
  default = ["com.example.micro:/oauth2redirect"]
}

variable "mobile_logout_urls" {
  type    = list(string)
  default = ["com.example.micro:/signout"]
}

variable "admin_callback_urls" {
  type    = list(string)
  default = ["http://localhost:3001/callback"]
}

variable "admin_logout_urls" {
  type    = list(string)
  default = ["http://localhost:3001/"]
}

variable "cors_allowed_origins" {
  description = "Browser origins allowed to call the API (the web apps). Empty = CORS off."
  type        = list(string)
  default     = ["http://localhost:3000", "http://localhost:3001"]
}

variable "allow_self_signup" {
  type    = bool
  default = true
}

variable "enable_service_client" {
  description = "Create the machine-to-machine client (Cognito bills it separately)."
  type        = bool
  default     = false
}

# --- how Terraform runs the database task ----------------------------------------------------------
variable "local_exec_interpreter" {
  description = "Shell that runs the database task script. On Windows: [\"C:/Program Files/Git/bin/bash.exe\", \"-c\"]."
  type        = list(string)
  default     = ["bash", "-c"]
}
