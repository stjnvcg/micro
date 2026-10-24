variable "name" {
  description = "Name of the load balancer and of the API."
  type        = string
}

variable "vpc_id" {
  type = string
}

variable "private_subnet_ids" {
  description = "Subnets of the internal load balancer and of the VPC link."
  type        = list(string)
}

variable "alb_security_group_id" {
  type = string
}

variable "vpc_link_security_group_id" {
  type = string
}

variable "services" {
  description = "Services behind the load balancer, with the port they listen on."
  type = map(object({
    port = number
  }))
}

variable "routes" {
  description = "Public routes: \"METHOD /path\" => the service that handles it and the scopes the token needs (Cognito form, for example orders/read). Anything not listed here is not reachable."
  type = map(object({
    service = string
    scopes  = list(string)
  }))

  validation {
    condition     = alltrue([for k in keys(var.routes) : can(regex("^(GET|POST|PUT|DELETE|PATCH) /", k))])
    error_message = "Route keys look like \"GET /orders/{id}\"."
  }
}

variable "jwt_issuer" {
  description = "Issuer of the access tokens (the Cognito user pool)."
  type        = string
}

variable "jwt_audience" {
  description = "Client ids whose tokens are accepted."
  type        = list(string)
}

variable "cors_allowed_origins" {
  description = "Browser origins allowed to call the API. API Gateway answers the preflight requests itself. Empty = CORS off."
  type        = list(string)
  default     = []
}

variable "throttling_rate_limit" {
  description = "Requests per second the API accepts in steady state (all callers together)."
  type        = number
  default     = 50
}

variable "throttling_burst_limit" {
  description = "Short bursts above the rate that are still accepted."
  type        = number
  default     = 100
}

variable "log_retention_days" {
  type    = number
  default = 14
}

variable "alerts_topic_arn" {
  description = "SNS topic told about server errors, or null for no alarm."
  type        = string
  default     = null
}
