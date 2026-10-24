data "aws_caller_identity" "current" {}
data "aws_region" "current" {}

locals {
  name       = "micro-${var.environment}"
  account_id = data.aws_caller_identity.current.account_id
  region     = data.aws_region.current.region

  # The messaging topology is defined in the Go code (events.Topology) and exported to this file by
  # `go run ./pkg/cmd/topology`. CI checks that the committed file is current.
  topology = jsondecode(file("${path.module}/../../topology.json"))

  services = toset(["order", "inventory", "notification"])
  ports    = { order = 8090, inventory = 8091, notification = 8092 }

  # A service consumes the queues named "<service>-service-..." and publishes to the topic
  # "<service>-...": the naming convention of the topology.
  queues_of = {
    for s in local.services : s => [for sub in local.topology.subscriptions : sub.queue if startswith(sub.queue, "${s}-service-")]
  }
  topics_of = {
    for s in local.services : s => [for t in local.topology.topics : t if startswith(t, "${s}-")]
  }

  sns_arn_prefix = "arn:aws:sns:${local.region}:${local.account_id}:"
  cluster_name   = local.name

  # --- the public routes: method and path => service and the scope a token needs -----------------------
  order_routes = {
    "POST /orders"             = { service = "order", scopes = ["orders/write"] }
    "GET /orders"              = { service = "order", scopes = ["orders/read"] }
    "GET /orders/{id}"         = { service = "order", scopes = ["orders/read"] }
    "POST /orders/{id}/cancel" = { service = "order", scopes = ["orders/write"] }
  }
  inventory_routes = var.expose_inventory_api ? {
    "PUT /stock/{product_id}"      = { service = "inventory", scopes = ["inventory/write"] }
    "GET /stock/{product_id}"      = { service = "inventory", scopes = ["inventory/read"] }
    "GET /reservations/{order_id}" = { service = "inventory", scopes = ["inventory/read"] }
  } : {}

  routed_services = merge(
    { order = { port = local.ports.order } },
    var.expose_inventory_api ? { inventory = { port = local.ports.inventory } } : {},
  )

  auth_environment = {
    AUTH_ISSUER   = module.identity.issuer
    AUTH_JWKS_URL = module.identity.jwks_url
    AUTH_AUDIENCE = join(",", module.identity.client_ids)
  }
}

# --- notifications ------------------------------------------------------------------------------------
# Not encrypted on purpose: CloudWatch alarms and AWS Budgets cannot publish to a topic that is
# encrypted with the AWS managed key (alias/aws/sns), and a customer managed key would need a key
# policy for both. The alerts carry no data of the application.
#trivy:ignore:AWS-0095
resource "aws_sns_topic" "alerts" {
  name = "${local.name}-alerts"
}

resource "aws_sns_topic_subscription" "alerts_email" {
  topic_arn = aws_sns_topic.alerts.arn
  protocol  = "email"
  endpoint  = var.alert_email
}

resource "aws_budgets_budget" "monthly" {
  name         = "${local.name}-monthly"
  budget_type  = "COST"
  limit_amount = tostring(var.monthly_budget_usd)
  limit_unit   = "USD"
  time_unit    = "MONTHLY"

  notification {
    comparison_operator        = "GREATER_THAN"
    threshold                  = 50
    threshold_type             = "PERCENTAGE"
    notification_type          = "ACTUAL"
    subscriber_email_addresses = [var.alert_email]
  }
  notification {
    comparison_operator        = "GREATER_THAN"
    threshold                  = 80
    threshold_type             = "PERCENTAGE"
    notification_type          = "ACTUAL"
    subscriber_email_addresses = [var.alert_email]
  }
  notification {
    comparison_operator        = "GREATER_THAN"
    threshold                  = 100
    threshold_type             = "PERCENTAGE"
    notification_type          = "FORECASTED"
    subscriber_email_addresses = [var.alert_email]
  }
}

# --- foundations ----------------------------------------------------------------------------------------
module "network" {
  source = "../../modules/network"

  name   = local.name
  region = local.region
}

resource "aws_ecs_cluster" "this" {
  name = local.cluster_name

  setting {
    name  = "containerInsights"
    value = "disabled" # extra metrics cost money; the logs and alarms are enough here
  }
}

resource "aws_ecs_cluster_capacity_providers" "this" {
  cluster_name       = aws_ecs_cluster.this.name
  capacity_providers = ["FARGATE", "FARGATE_SPOT"]
}

module "ecr" {
  source = "../../modules/ecr"

  name_prefix  = local.name
  services     = local.services
  force_delete = var.force_delete_repositories
}

module "messaging" {
  source = "../../modules/messaging"

  name_prefix      = local.name
  topology         = local.topology
  alerts_topic_arn = aws_sns_topic.alerts.arn
}

module "identity" {
  source = "../../modules/identity"

  name          = local.name
  domain_prefix = "${local.name}-${local.account_id}"

  web_callback_urls    = var.web_callback_urls
  web_logout_urls      = var.web_logout_urls
  mobile_callback_urls = var.mobile_callback_urls
  mobile_logout_urls   = var.mobile_logout_urls
  admin_callback_urls  = var.admin_callback_urls
  admin_logout_urls    = var.admin_logout_urls

  allow_self_signup     = var.allow_self_signup
  enable_service_client = var.enable_service_client
  deletion_protection   = var.deletion_protection
}

module "data" {
  source = "../../modules/data"

  name                       = local.name
  private_subnet_ids         = module.network.private_subnet_ids
  database_security_group_id = module.network.security_group_ids.database
  cache_security_group_id    = module.network.security_group_ids.cache

  cluster_arn            = aws_ecs_cluster.this.arn
  task_subnet_ids        = module.network.public_subnet_ids
  task_security_group_id = module.network.security_group_ids.service

  deletion_protection    = var.deletion_protection
  secret_recovery_days   = var.deletion_protection ? 7 : 0
  aws_profile            = var.aws_profile
  local_exec_interpreter = var.local_exec_interpreter

  depends_on = [aws_ecs_cluster_capacity_providers.this]
}

module "gateway" {
  source = "../../modules/gateway"

  name                       = local.name
  vpc_id                     = module.network.vpc_id
  private_subnet_ids         = module.network.private_subnet_ids
  alb_security_group_id      = module.network.security_group_ids.alb
  vpc_link_security_group_id = module.network.security_group_ids.vpc_link

  services = local.routed_services
  routes   = merge(local.order_routes, local.inventory_routes)

  jwt_issuer           = module.identity.issuer
  jwt_audience         = module.identity.client_ids
  cors_allowed_origins = var.cors_allowed_origins

  throttling_rate_limit  = var.throttling_rate_limit
  throttling_burst_limit = var.throttling_burst_limit
  alerts_topic_arn       = aws_sns_topic.alerts.arn
}

# --- what each service may do -------------------------------------------------------------------------------
# Publish to its own topic and consume its own queue(s): nothing else, and no permission to create
# or look up topics (the services build topic ARNs from SNS_TOPIC_ARN_PREFIX).
data "aws_iam_policy_document" "task" {
  for_each = local.services

  dynamic "statement" {
    for_each = length(local.topics_of[each.key]) > 0 ? [1] : []
    content {
      sid       = "PublishOwnEvents"
      actions   = ["sns:Publish"]
      resources = [for t in local.topics_of[each.key] : module.messaging.topic_arns[t]]
    }
  }

  dynamic "statement" {
    for_each = length(local.queues_of[each.key]) > 0 ? [1] : []
    content {
      sid = "ConsumeOwnQueues"
      actions = [
        "sqs:ReceiveMessage",
        "sqs:DeleteMessage",
        "sqs:ChangeMessageVisibility",
        "sqs:GetQueueUrl",
        "sqs:GetQueueAttributes",
      ]
      resources = [for q in local.queues_of[each.key] : module.messaging.queue_arns[q]]
    }
  }
}

module "order" {
  source = "../../modules/service"

  name        = "${local.name}-order"
  cluster_arn = aws_ecs_cluster.this.arn
  image       = "${module.ecr.repository_urls["order"]}:bootstrap"
  port        = local.ports.order

  environment = merge(local.auth_environment, {
    HTTP_ADDR             = ":${local.ports.order}"
    AWS_REGION            = local.region
    SNS_TOPIC_ARN_PREFIX  = local.sns_arn_prefix
    REDIS_ADDR            = "${module.data.cache_address}:6379"
    REDIS_TLS             = "true"
    CACHE_TTL             = "5m"
    RUN_MIGRATIONS        = "true"
    EVENTS_ENABLED        = "true"
    EVENTS_AUTO_PROVISION = "false"
    LOG_LEVEL             = "info"
  })
  secrets = {
    DATABASE_URL   = "${module.data.secret_arns["order"]}:database_url::"
    REDIS_PASSWORD = "${module.data.secret_arns["order"]}:redis_auth_token::"
  }
  secret_arns      = [module.data.secret_arns["order"]]
  task_policy_json = data.aws_iam_policy_document.task["order"].json

  subnet_ids        = module.network.public_subnet_ids
  security_group_id = module.network.security_group_ids.service
  load_balanced     = true
  target_group_arn  = module.gateway.target_group_arns["order"]
  use_spot          = var.use_fargate_spot

  depends_on = [module.data, aws_ecs_cluster_capacity_providers.this]
}

module "inventory" {
  source = "../../modules/service"

  name        = "${local.name}-inventory"
  cluster_arn = aws_ecs_cluster.this.arn
  image       = "${module.ecr.repository_urls["inventory"]}:bootstrap"
  port        = local.ports.inventory

  environment = merge(local.auth_environment, {
    HTTP_ADDR             = ":${local.ports.inventory}"
    AWS_REGION            = local.region
    SNS_TOPIC_ARN_PREFIX  = local.sns_arn_prefix
    RUN_MIGRATIONS        = "true"
    EVENTS_ENABLED        = "true"
    EVENTS_AUTO_PROVISION = "false"
    LOG_LEVEL             = "info"
  })
  secrets = {
    DATABASE_URL = "${module.data.secret_arns["inventory"]}:database_url::"
  }
  secret_arns      = [module.data.secret_arns["inventory"]]
  task_policy_json = data.aws_iam_policy_document.task["inventory"].json

  subnet_ids        = module.network.public_subnet_ids
  security_group_id = module.network.security_group_ids.service
  load_balanced     = var.expose_inventory_api
  target_group_arn  = var.expose_inventory_api ? module.gateway.target_group_arns["inventory"] : null
  use_spot          = var.use_fargate_spot

  depends_on = [module.data, aws_ecs_cluster_capacity_providers.this]
}

module "notification" {
  source = "../../modules/service"

  name        = "${local.name}-notification"
  cluster_arn = aws_ecs_cluster.this.arn
  image       = "${module.ecr.repository_urls["notification"]}:bootstrap"
  port        = null # a pure consumer: nothing is routed to it

  environment = {
    HTTP_ADDR             = ":${local.ports.notification}"
    AWS_REGION            = local.region
    REDIS_ADDR            = "${module.data.cache_address}:6379"
    REDIS_TLS             = "true"
    EVENTS_AUTO_PROVISION = "false"
    LOG_LEVEL             = "info"
  }
  secrets = {
    REDIS_PASSWORD = "${module.data.secret_arns["notification"]}:redis_auth_token::"
  }
  secret_arns      = [module.data.secret_arns["notification"]]
  task_policy_json = data.aws_iam_policy_document.task["notification"].json

  subnet_ids        = module.network.public_subnet_ids
  security_group_id = module.network.security_group_ids.service
  use_spot          = var.use_fargate_spot

  depends_on = [module.data, aws_ecs_cluster_capacity_providers.this]
}

# --- the release pipeline --------------------------------------------------------------------------------------
module "github_deploy" {
  source = "../../modules/github_deploy"

  name                 = "${local.name}-github-deploy"
  github_repository    = var.github_repository
  github_environment   = var.github_environment
  create_oidc_provider = var.create_github_oidc_provider

  ecr_repository_arns = values(module.ecr.repository_arns)
  cluster_arn         = aws_ecs_cluster.this.arn
  service_arns        = [module.order.service_arn, module.inventory.service_arn, module.notification.service_arn]
  passable_role_arns = [
    module.order.task_role_arn, module.order.execution_role_arn,
    module.inventory.task_role_arn, module.inventory.execution_role_arn,
    module.notification.task_role_arn, module.notification.execution_role_arn,
  ]
}
