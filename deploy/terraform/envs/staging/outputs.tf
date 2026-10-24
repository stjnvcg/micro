output "api_endpoint" {
  description = "Public HTTPS address of the API."
  value       = module.gateway.api_endpoint
}

output "sign_in_domain" {
  description = "Hosted sign-in pages and token endpoint of Cognito."
  value       = module.identity.sign_in_domain
}

output "cognito" {
  description = "Settings for the clients."
  value = {
    user_pool_id = module.identity.user_pool_id
    issuer       = module.identity.issuer
    clients      = module.identity.clients
  }
}

output "ecr_repositories" {
  value = module.ecr.repository_urls
}

output "github_environment_variables" {
  description = "Set these as variables of the GitHub environment (Settings > Environments)."
  value = {
    AWS_REGION      = local.region
    AWS_ROLE_ARN    = module.github_deploy.role_arn
    ECS_CLUSTER     = aws_ecs_cluster.this.name
    ECR_REPOSITORY  = local.name # the repositories are <this>-order, -inventory, -notification
    API_ENDPOINT    = module.gateway.api_endpoint
    ECS_SERVICE_FMT = "${local.name}-<service>"
  }
}

output "try_it" {
  description = "How to create a first user and call the API."
  value       = <<-EOT
    # 1. an admin user (the temporary password is sent to the address; choose one when signing in)
    aws cognito-idp admin-create-user --user-pool-id ${module.identity.user_pool_id} --username you@example.com \
      --user-attributes Name=email,Value=you@example.com Name=email_verified,Value=true
    aws cognito-idp admin-add-user-to-group --user-pool-id ${module.identity.user_pool_id} --username you@example.com --group-name admin

    # 2. sign in at (client "admin" for stock, "web" for orders):
    #    ${module.identity.sign_in_domain}/oauth2/authorize?client_id=<client id>&response_type=code&scope=openid+inventory/write&redirect_uri=<callback>&code_challenge=...&code_challenge_method=S256

    # 3. call the API with the access token
    curl -H "Authorization: Bearer $TOKEN" ${module.gateway.api_endpoint}/orders
  EOT
}
