terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

# The only way in from the internet:
#
#   client --HTTPS--> API Gateway (HTTP API) --VPC link--> internal load balancer --> Fargate tasks
#
# API Gateway terminates TLS with its own certificate, checks the JWT and the scope of the route
# and throttles; only requests that pass reach the load balancer, which has no public address. A
# request for a path that is not a declared route is refused by the gateway, so nothing else (health
# endpoints, for example) is reachable from outside. The services verify the token again themselves.

data "aws_region" "current" {}

locals {
  # "POST /orders/{id}/cancel" -> "/orders/*": the load balancer routes by path prefix, the gateway by method and path.
  route_paths = {
    for key, r in var.routes : key => replace(split(" ", key)[1], "/\\{[^}]+\\}.*$/", "*")
  }

  # path patterns per service, for the load balancer rule
  service_patterns = {
    for svc in keys(var.services) : svc => distinct(flatten([
      for key, r in var.routes : (
        r.service != svc ? [] : (
          endswith(local.route_paths[key], "/*")
          ? [local.route_paths[key], trimsuffix(local.route_paths[key], "/*")]
          : [local.route_paths[key]]
        )
      )
    ]))
  }
}

# --- internal load balancer -----------------------------------------------------------------
resource "aws_lb" "this" {
  name               = var.name
  internal           = true
  load_balancer_type = "application"
  subnets            = var.private_subnet_ids
  security_groups    = [var.alb_security_group_id]

  drop_invalid_header_fields = true
  idle_timeout               = 60
}

resource "aws_lb_target_group" "this" {
  for_each = var.services

  name        = "${var.name}-${each.key}"
  vpc_id      = var.vpc_id
  port        = each.value.port
  protocol    = "HTTP"
  target_type = "ip"

  deregistration_delay = 30

  health_check {
    path                = "/readyz"
    matcher             = "200"
    interval            = 15
    timeout             = 5
    healthy_threshold   = 2
    unhealthy_threshold = 3
  }
}

# Plain HTTP on purpose: the load balancer is internal, with no public address, and is reached only by
# the API Gateway VPC link inside the VPC. TLS to the public side ends at API Gateway. Encrypting this
# last hop would need a certificate for a domain name that the load balancer answers to.
#trivy:ignore:AWS-0054
resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.this.arn
  port              = 80
  protocol          = "HTTP"

  default_action {
    type = "fixed-response"
    fixed_response {
      content_type = "application/json"
      message_body = "{\"error\":\"not found\"}"
      status_code  = "404"
    }
  }
}

resource "aws_lb_listener_rule" "service" {
  for_each = var.services

  listener_arn = aws_lb_listener.http.arn
  priority     = 100 + index(sort(keys(var.services)), each.key)

  action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.this[each.key].arn
  }

  condition {
    path_pattern {
      values = local.service_patterns[each.key]
    }
  }
}

# --- API Gateway -------------------------------------------------------------------------------------------
resource "aws_apigatewayv2_api" "this" {
  name          = var.name
  protocol_type = "HTTP"
  description   = "Public entry point of ${var.name}"

  dynamic "cors_configuration" {
    for_each = length(var.cors_allowed_origins) > 0 ? [1] : []
    content {
      allow_origins = var.cors_allowed_origins
      allow_methods = ["GET", "POST", "PUT", "OPTIONS"]
      allow_headers = ["authorization", "content-type"]
      max_age       = 600
    }
  }
}

resource "aws_apigatewayv2_vpc_link" "this" {
  name               = var.name
  subnet_ids         = var.private_subnet_ids
  security_group_ids = [var.vpc_link_security_group_id]
}

resource "aws_apigatewayv2_integration" "alb" {
  api_id                 = aws_apigatewayv2_api.this.id
  integration_type       = "HTTP_PROXY"
  integration_method     = "ANY"
  integration_uri        = aws_lb_listener.http.arn
  connection_type        = "VPC_LINK"
  connection_id          = aws_apigatewayv2_vpc_link.this.id
  payload_format_version = "1.0"
  timeout_milliseconds   = 29000
}

resource "aws_apigatewayv2_authorizer" "jwt" {
  api_id           = aws_apigatewayv2_api.this.id
  name             = "cognito"
  authorizer_type  = "JWT"
  identity_sources = ["$request.header.Authorization"]

  jwt_configuration {
    issuer   = var.jwt_issuer
    audience = var.jwt_audience
  }
}

resource "aws_apigatewayv2_route" "this" {
  for_each = var.routes

  api_id               = aws_apigatewayv2_api.this.id
  route_key            = each.key
  target               = "integrations/${aws_apigatewayv2_integration.alb.id}"
  authorization_type   = "JWT"
  authorizer_id        = aws_apigatewayv2_authorizer.jwt.id
  authorization_scopes = each.value.scopes
}

resource "aws_cloudwatch_log_group" "access" {
  # vendedlogs: log groups under this prefix are not subject to the resource policy size limit
  name              = "/aws/vendedlogs/apigw/${var.name}"
  retention_in_days = var.log_retention_days
}

resource "aws_apigatewayv2_stage" "default" {
  api_id      = aws_apigatewayv2_api.this.id
  name        = "$default"
  auto_deploy = true

  default_route_settings {
    throttling_rate_limit  = var.throttling_rate_limit
    throttling_burst_limit = var.throttling_burst_limit
  }

  access_log_settings {
    destination_arn = aws_cloudwatch_log_group.access.arn
    # No tokens or bodies, only what is needed to investigate an incident.
    format = jsonencode({
      requestId        = "$context.requestId"
      time             = "$context.requestTime"
      ip               = "$context.identity.sourceIp"
      method           = "$context.httpMethod"
      route            = "$context.routeKey"
      path             = "$context.path"
      status           = "$context.status"
      authorizerError  = "$context.authorizer.error"
      integrationError = "$context.integrationErrorMessage"
      latencyMs        = "$context.responseLatency"
      responseBytes    = "$context.responseLength"
    })
  }
}

resource "aws_cloudwatch_metric_alarm" "api_5xx" {
  count = var.alerts_topic_arn == null ? 0 : 1

  alarm_name          = "${var.name}-api-5xx"
  alarm_description   = "The API returned server errors."
  namespace           = "AWS/ApiGateway"
  metric_name         = "5xx"
  dimensions          = { ApiId = aws_apigatewayv2_api.this.id }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 5
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [var.alerts_topic_arn]
}
