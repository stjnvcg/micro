terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
  }
}

# The release workflow deploys with short-lived credentials obtained through OpenID Connect: GitHub
# proves to AWS which repository, and which environment of it, is calling, and AWS hands out
# temporary credentials for this role. There is no access key anywhere.
#
# The role can only ship new images: push to the ECR repositories of the services, register a task
# definition revision and move the services to it. It cannot change infrastructure.

variable "name" {
  description = "Name of the role."
  type        = string
}

variable "github_repository" {
  description = "Repository allowed to assume the role, as owner/name."
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$", var.github_repository))
    error_message = "Use the form owner/name."
  }
}

variable "github_environment" {
  description = "GitHub environment whose jobs may assume the role. Protecting that environment (required reviewers, branch rules) is what protects the deployment."
  type        = string
}

variable "create_oidc_provider" {
  description = "Create the GitHub identity provider of the account. An account has only one: set false if it exists already."
  type        = bool
  default     = true
}

variable "ecr_repository_arns" {
  description = "Repositories the pipeline may push to."
  type        = list(string)
}

variable "cluster_arn" {
  type = string
}

variable "service_arns" {
  description = "ECS services the pipeline may update."
  type        = list(string)
}

variable "passable_role_arns" {
  description = "Task and execution roles of the services. The pipeline hands them to ECS and to nothing else."
  type        = list(string)
}

locals {
  provider_url = "https://token.actions.githubusercontent.com"
}

resource "aws_iam_openid_connect_provider" "github" {
  count = var.create_oidc_provider ? 1 : 0

  url            = local.provider_url
  client_id_list = ["sts.amazonaws.com"]
}

data "aws_iam_openid_connect_provider" "github" {
  count = var.create_oidc_provider ? 0 : 1
  url   = local.provider_url
}

locals {
  provider_arn = var.create_oidc_provider ? aws_iam_openid_connect_provider.github[0].arn : data.aws_iam_openid_connect_provider.github[0].arn
}

data "aws_iam_policy_document" "trust" {
  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]

    principals {
      type        = "Federated"
      identifiers = [local.provider_arn]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }

    # Exactly this repository and this environment: a fork, another repository or another
    # environment of this repository gets nothing.
    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = ["repo:${var.github_repository}:environment:${var.github_environment}"]
    }
  }
}

resource "aws_iam_role" "deploy" {
  name                 = var.name
  assume_role_policy   = data.aws_iam_policy_document.trust.json
  max_session_duration = 3600
}

data "aws_iam_policy_document" "deploy" {
  statement {
    sid       = "EcrLogin"
    actions   = ["ecr:GetAuthorizationToken"]
    resources = ["*"]
  }

  statement {
    sid = "EcrPushAndRead"
    actions = [
      "ecr:BatchCheckLayerAvailability",
      "ecr:BatchGetImage",
      "ecr:CompleteLayerUpload",
      "ecr:DescribeImages",
      "ecr:GetDownloadUrlForLayer",
      "ecr:InitiateLayerUpload",
      "ecr:PutImage",
      "ecr:UploadLayerPart",
    ]
    resources = var.ecr_repository_arns
  }

  statement {
    sid       = "EcsReadTaskDefinitions"
    actions   = ["ecs:DescribeTaskDefinition", "ecs:ListTaskDefinitions"]
    resources = ["*"] # these actions do not support resource-level permissions
  }

  statement {
    sid       = "EcsRegisterRevisions"
    actions   = ["ecs:RegisterTaskDefinition"]
    resources = ["*"] # resource-level permissions are not supported here either; iam:PassRole below is the guard
  }

  statement {
    sid       = "EcsMoveServices"
    actions   = ["ecs:DescribeServices", "ecs:UpdateService"]
    resources = var.service_arns
  }

  statement {
    sid       = "EcsTasksOfTheCluster"
    actions   = ["ecs:DescribeTasks", "ecs:ListTasks"]
    resources = ["*"]
    condition {
      test     = "ArnEquals"
      variable = "ecs:cluster"
      values   = [var.cluster_arn]
    }
  }

  # A pipeline that can register task definitions could otherwise run a container as any role of the
  # account. It may pass only the roles of these services, and only to ECS.
  statement {
    sid       = "PassServiceRoles"
    actions   = ["iam:PassRole"]
    resources = var.passable_role_arns
    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["ecs-tasks.amazonaws.com"]
    }
  }
}

resource "aws_iam_role_policy" "deploy" {
  name   = "deploy"
  role   = aws_iam_role.deploy.id
  policy = data.aws_iam_policy_document.deploy.json
}

output "role_arn" {
  description = "Set as the AWS_ROLE_ARN variable of the GitHub environment."
  value       = aws_iam_role.deploy.arn
}
