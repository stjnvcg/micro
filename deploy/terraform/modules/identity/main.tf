terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

# Amazon Cognito is the identity provider in AWS, the counterpart of the local Keycloak.
# The services only learn an issuer, a key set URL and the accepted client ids.
#
# Scopes are "<resource server>/<scope>", for example orders/read. The services read that as
# orders:read, the form used with Keycloak.

variable "name" {
  description = "Name of the user pool."
  type        = string
}

variable "domain_prefix" {
  description = "Prefix of the sign-in domain (<prefix>.auth.<region>.amazoncognito.com). Must be unique in the region."
  type        = string
}

variable "web_callback_urls" {
  description = "Where the web app receives the authorization code. HTTPS, or http://localhost for development."
  type        = list(string)
}

variable "web_logout_urls" {
  description = "Where the web app sends users after sign-out."
  type        = list(string)
}

variable "mobile_callback_urls" {
  description = "Redirect URIs of the mobile app (a custom scheme such as com.example.micro:/oauth2redirect)."
  type        = list(string)
}

variable "mobile_logout_urls" {
  description = "Sign-out redirect URIs of the mobile app."
  type        = list(string)
}

variable "admin_callback_urls" {
  description = "Redirect URIs of the back-office web app that manages stock."
  type        = list(string)
}

variable "admin_logout_urls" {
  description = "Sign-out redirect URIs of the back-office web app."
  type        = list(string)
}

variable "allow_self_signup" {
  description = "Let people create their own account. Turn off to invite users instead."
  type        = bool
  default     = true
}

variable "enable_service_client" {
  description = "Create a confidential client for machine-to-machine calls (client credentials). Cognito bills these separately (about 6 USD per client and month), so it is off by default."
  type        = bool
  default     = false
}

variable "deletion_protection" {
  description = "Refuse to delete the user pool. Turn on outside throwaway environments."
  type        = bool
  default     = false
}

locals {
  orders_scopes    = ["orders/read", "orders/write"]
  inventory_scopes = ["inventory/read", "inventory/write"]
}

resource "aws_cognito_user_pool" "this" {
  name = var.name

  # Essentials is the tier with the managed login pages; the first 10,000 monthly users are free.
  user_pool_tier      = "ESSENTIALS"
  deletion_protection = var.deletion_protection ? "ACTIVE" : "INACTIVE"

  username_attributes      = ["email"]
  auto_verified_attributes = ["email"]

  password_policy {
    minimum_length                   = 12
    require_lowercase                = true
    require_uppercase                = true
    require_numbers                  = true
    require_symbols                  = false
    temporary_password_validity_days = 3
  }

  mfa_configuration = "OPTIONAL"
  software_token_mfa_configuration {
    enabled = true
  }

  account_recovery_setting {
    recovery_mechanism {
      name     = "verified_email"
      priority = 1
    }
  }

  admin_create_user_config {
    allow_admin_create_user_only = !var.allow_self_signup
  }

  # Sign-in names are treated case-insensitively, and nobody can learn whether an address has an account.
  username_configuration {
    case_sensitive = false
  }
}

# --- resource servers: the scopes of the two APIs -----------------------------------
resource "aws_cognito_resource_server" "orders" {
  user_pool_id = aws_cognito_user_pool.this.id
  identifier   = "orders"
  name         = "Orders API"

  scope {
    scope_name        = "read"
    scope_description = "Read your own orders"
  }
  scope {
    scope_name        = "write"
    scope_description = "Place and cancel your own orders"
  }
}

resource "aws_cognito_resource_server" "inventory" {
  user_pool_id = aws_cognito_user_pool.this.id
  identifier   = "inventory"
  name         = "Inventory API"

  scope {
    scope_name        = "read"
    scope_description = "Read stock levels and reservations"
  }
  scope {
    scope_name        = "write"
    scope_description = "Change stock levels"
  }
}

# --- groups -----------------------------------------------------------------------
# Members show up in the token as cognito:groups, which the inventory service reads as roles.
resource "aws_cognito_user_group" "admin" {
  user_pool_id = aws_cognito_user_pool.this.id
  name         = "admin"
  description  = "Manages stock and looks up reservations"
}

resource "aws_cognito_user_group" "customer" {
  user_pool_id = aws_cognito_user_pool.this.id
  name         = "customer"
  description  = "Places and follows their own orders"
}

# --- app clients -----------------------------------------------------------------------
# Public clients (browser, phone): authorization code with PKCE, no secret, no password flows.
# Every sign-in goes through the hosted pages, so passwords never reach the apps.

resource "aws_cognito_user_pool_client" "web" {
  name         = "web"
  user_pool_id = aws_cognito_user_pool.this.id

  generate_secret                      = false
  allowed_oauth_flows_user_pool_client = true
  allowed_oauth_flows                  = ["code"]
  allowed_oauth_scopes                 = concat(["openid", "email"], local.orders_scopes)
  supported_identity_providers         = ["COGNITO"]
  callback_urls                        = var.web_callback_urls
  logout_urls                          = var.web_logout_urls

  explicit_auth_flows           = ["ALLOW_REFRESH_TOKEN_AUTH"]
  prevent_user_existence_errors = "ENABLED"
  enable_token_revocation       = true

  access_token_validity  = 5
  id_token_validity      = 5
  refresh_token_validity = 7
  token_validity_units {
    access_token  = "minutes"
    id_token      = "minutes"
    refresh_token = "days"
  }

  refresh_token_rotation {
    feature                    = "ENABLED"
    retry_grace_period_seconds = 10
  }

  depends_on = [aws_cognito_resource_server.orders]
}

resource "aws_cognito_user_pool_client" "mobile" {
  name         = "mobile"
  user_pool_id = aws_cognito_user_pool.this.id

  generate_secret                      = false
  allowed_oauth_flows_user_pool_client = true
  allowed_oauth_flows                  = ["code"]
  allowed_oauth_scopes                 = concat(["openid", "email"], local.orders_scopes)
  supported_identity_providers         = ["COGNITO"]
  callback_urls                        = var.mobile_callback_urls
  logout_urls                          = var.mobile_logout_urls

  explicit_auth_flows           = ["ALLOW_REFRESH_TOKEN_AUTH"]
  prevent_user_existence_errors = "ENABLED"
  enable_token_revocation       = true

  access_token_validity  = 5
  id_token_validity      = 5
  refresh_token_validity = 30
  token_validity_units {
    access_token  = "minutes"
    id_token      = "minutes"
    refresh_token = "days"
  }

  refresh_token_rotation {
    feature                    = "ENABLED"
    retry_grace_period_seconds = 10
  }

  depends_on = [aws_cognito_resource_server.orders]
}

# The back-office app is the only public client that may ask for the inventory scopes. A customer
# who signs in there still lacks the admin group, which the inventory service also requires.
resource "aws_cognito_user_pool_client" "admin" {
  name         = "admin"
  user_pool_id = aws_cognito_user_pool.this.id

  generate_secret                      = false
  allowed_oauth_flows_user_pool_client = true
  allowed_oauth_flows                  = ["code"]
  allowed_oauth_scopes                 = concat(["openid", "email"], local.inventory_scopes)
  supported_identity_providers         = ["COGNITO"]
  callback_urls                        = var.admin_callback_urls
  logout_urls                          = var.admin_logout_urls

  explicit_auth_flows           = ["ALLOW_REFRESH_TOKEN_AUTH"]
  prevent_user_existence_errors = "ENABLED"
  enable_token_revocation       = true

  access_token_validity  = 5
  id_token_validity      = 5
  refresh_token_validity = 1
  token_validity_units {
    access_token  = "minutes"
    id_token      = "minutes"
    refresh_token = "days"
  }

  refresh_token_rotation {
    feature                    = "ENABLED"
    retry_grace_period_seconds = 10
  }

  depends_on = [aws_cognito_resource_server.inventory]
}

# Machine-to-machine: no user, a secret, access tokens only.
resource "aws_cognito_user_pool_client" "service" {
  count = var.enable_service_client ? 1 : 0

  name         = "service"
  user_pool_id = aws_cognito_user_pool.this.id

  generate_secret                      = true
  allowed_oauth_flows_user_pool_client = true
  allowed_oauth_flows                  = ["client_credentials"]
  allowed_oauth_scopes                 = local.inventory_scopes
  supported_identity_providers         = ["COGNITO"]

  explicit_auth_flows = []

  access_token_validity = 60
  token_validity_units {
    access_token = "minutes"
  }

  depends_on = [aws_cognito_resource_server.inventory]
}

# --- sign-in pages ------------------------------------------------------------------------
resource "aws_cognito_user_pool_domain" "this" {
  domain                = var.domain_prefix
  user_pool_id          = aws_cognito_user_pool.this.id
  managed_login_version = 2
}

# Managed login shows nothing for a client without a branding style. Cognito's defaults will do.
resource "aws_cognito_managed_login_branding" "public" {
  for_each = {
    web    = aws_cognito_user_pool_client.web.id
    mobile = aws_cognito_user_pool_client.mobile.id
    admin  = aws_cognito_user_pool_client.admin.id
  }

  user_pool_id                = aws_cognito_user_pool.this.id
  client_id                   = each.value
  use_cognito_provided_values = true

  depends_on = [aws_cognito_user_pool_domain.this]
}

data "aws_region" "current" {}

locals {
  issuer = "https://cognito-idp.${data.aws_region.current.region}.amazonaws.com/${aws_cognito_user_pool.this.id}"
}

output "issuer" {
  description = "Value of the iss claim: AUTH_ISSUER of the services."
  value       = local.issuer
}

output "jwks_url" {
  description = "Where the signing keys are published: AUTH_JWKS_URL of the services."
  value       = "${local.issuer}/.well-known/jwks.json"
}

output "client_ids" {
  description = "Ids of the clients allowed to call the APIs: AUTH_AUDIENCE of the services."
  value = concat(
    [
      aws_cognito_user_pool_client.web.id,
      aws_cognito_user_pool_client.mobile.id,
      aws_cognito_user_pool_client.admin.id,
    ],
    aws_cognito_user_pool_client.service[*].id,
  )
}

output "clients" {
  description = "Client id by name."
  value = merge(
    {
      web    = aws_cognito_user_pool_client.web.id
      mobile = aws_cognito_user_pool_client.mobile.id
      admin  = aws_cognito_user_pool_client.admin.id
    },
    { for c in aws_cognito_user_pool_client.service : "service" => c.id },
  )
}

output "user_pool_id" {
  value = aws_cognito_user_pool.this.id
}

output "sign_in_domain" {
  description = "Base URL of the hosted sign-in pages and the token endpoint (/oauth2/token)."
  value       = "https://${aws_cognito_user_pool_domain.this.domain}.auth.${data.aws_region.current.region}.amazoncognito.com"
}
