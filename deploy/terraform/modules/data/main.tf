terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0"
    }
    random = {
      source  = "hashicorp/random"
      version = ">= 3.6"
    }
  }
}

# One PostgreSQL instance with one database and one login role per service (database-per-service
# at the price of a single instance), one Redis-compatible cache, and the secrets that carry the
# connection settings to the services. Nothing here has a public address.

data "aws_region" "current" {}
data "aws_caller_identity" "current" {}

locals {
  db_name_orders    = "orders"
  db_name_inventory = "inventory"
  db_user_orders    = "orders_svc"
  db_user_inventory = "inventory_svc"
}

# --- credentials ---------------------------------------------------------------------
# Alphanumeric only: the passwords end up inside connection URLs.
resource "random_password" "orders_db" {
  length  = 32
  special = false
}

resource "random_password" "inventory_db" {
  length  = 32
  special = false
}

# ElastiCache AUTH token: 16-128 printable characters, without @ " /
resource "random_password" "redis" {
  length  = 40
  special = false
}

# --- PostgreSQL -------------------------------------------------------------------------
resource "aws_db_subnet_group" "this" {
  name       = var.name
  subnet_ids = var.private_subnet_ids
}

# Password authentication with secrets from Secrets Manager is what the services implement; IAM database
# authentication would need token handling in the services. Deletion protection is the variable
# deletion_protection: off for a throwaway environment, on elsewhere.
#trivy:ignore:AWS-0176
#trivy:ignore:AWS-0177
resource "aws_db_instance" "this" {
  identifier     = var.name
  engine         = "postgres"
  engine_version = var.postgres_version
  instance_class = var.db_instance_class

  allocated_storage = var.db_storage_gb
  storage_type      = "gp3"
  storage_encrypted = true

  username = "dbadmin"
  # RDS creates the master password in Secrets Manager and never shows it to Terraform.
  manage_master_user_password = true
  db_name                     = "postgres"

  db_subnet_group_name   = aws_db_subnet_group.this.name
  vpc_security_group_ids = [var.database_security_group_id]
  publicly_accessible    = false
  multi_az               = var.db_multi_az

  backup_retention_period    = var.db_backup_retention_days
  auto_minor_version_upgrade = true
  copy_tags_to_snapshot      = true
  deletion_protection        = var.deletion_protection
  skip_final_snapshot        = !var.deletion_protection
  final_snapshot_identifier  = var.deletion_protection ? "${var.name}-final" : null
  apply_immediately          = true
}

# --- cache ---------------------------------------------------------------------------------
resource "aws_elasticache_subnet_group" "this" {
  name       = var.name
  subnet_ids = var.private_subnet_ids
}

resource "aws_elasticache_replication_group" "this" {
  replication_group_id = var.name
  description          = "Cache of ${var.name}"

  engine         = "valkey"
  engine_version = var.cache_engine_version
  node_type      = var.cache_node_type
  port           = 6379

  num_cache_clusters         = 1
  automatic_failover_enabled = false

  subnet_group_name  = aws_elasticache_subnet_group.this.name
  security_group_ids = [var.cache_security_group_id]

  at_rest_encryption_enabled = true
  transit_encryption_enabled = true
  auth_token                 = random_password.redis.result

  apply_immediately = true
}

# --- secrets: one per service, so a service can read nothing but its own ---------------------------------
locals {
  orders_database_url    = "postgres://${local.db_user_orders}:${random_password.orders_db.result}@${aws_db_instance.this.address}:${aws_db_instance.this.port}/${local.db_name_orders}?sslmode=require"
  inventory_database_url = "postgres://${local.db_user_inventory}:${random_password.inventory_db.result}@${aws_db_instance.this.address}:${aws_db_instance.this.port}/${local.db_name_inventory}?sslmode=require"

  secrets = {
    order = {
      database_url     = local.orders_database_url
      db_password      = random_password.orders_db.result
      redis_auth_token = random_password.redis.result
    }
    inventory = {
      database_url = local.inventory_database_url
      db_password  = random_password.inventory_db.result
    }
    notification = {
      redis_auth_token = random_password.redis.result
    }
  }
}

resource "aws_secretsmanager_secret" "service" {
  for_each = local.secrets

  name        = "${var.name}/${each.key}"
  description = "Connection settings of the ${each.key} service"
  # 0 deletes at once, so that a destroyed and recreated environment can reuse the name.
  recovery_window_in_days = var.secret_recovery_days
}

resource "aws_secretsmanager_secret_version" "service" {
  for_each = local.secrets

  secret_id     = aws_secretsmanager_secret.service[each.key].id
  secret_string = jsonencode(each.value)
}

# --- creating the per-service databases ------------------------------------------------------------------
# The databases cannot be created from outside the VPC, so a one-off Fargate task does it with psql.
resource "aws_cloudwatch_log_group" "db_init" {
  name              = "/ecs/${var.name}-db-init"
  retention_in_days = 14
}

data "aws_iam_policy_document" "ecs_tasks_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ecs-tasks.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [data.aws_caller_identity.current.account_id]
    }
  }
}

resource "aws_iam_role" "db_init_execution" {
  name               = "${var.name}-db-init-execution"
  assume_role_policy = data.aws_iam_policy_document.ecs_tasks_assume.json
}

resource "aws_iam_role_policy_attachment" "db_init_execution" {
  role       = aws_iam_role.db_init_execution.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"
}

data "aws_iam_policy_document" "db_init_secrets" {
  statement {
    actions = ["secretsmanager:GetSecretValue"]
    resources = [
      aws_db_instance.this.master_user_secret[0].secret_arn,
      aws_secretsmanager_secret.service["order"].arn,
      aws_secretsmanager_secret.service["inventory"].arn,
    ]
  }
}

resource "aws_iam_role_policy" "db_init_secrets" {
  name   = "read-database-secrets"
  role   = aws_iam_role.db_init_execution.id
  policy = data.aws_iam_policy_document.db_init_secrets.json
}

resource "aws_ecs_task_definition" "db_init" {
  family                   = "${var.name}-db-init"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = 256
  memory                   = 512
  execution_role_arn       = aws_iam_role.db_init_execution.arn

  container_definitions = jsonencode([{
    name      = "psql"
    image     = "public.ecr.aws/docker/library/postgres:17-alpine"
    essential = true
    command   = ["sh", "-c", file("${path.module}/db-init.sh")]

    environment = [
      { name = "PGHOST", value = aws_db_instance.this.address },
      { name = "PGPORT", value = tostring(aws_db_instance.this.port) },
      { name = "PGDATABASE", value = "postgres" },
      { name = "PGSSLMODE", value = "require" },
    ]
    secrets = [
      { name = "PGUSER", valueFrom = "${aws_db_instance.this.master_user_secret[0].secret_arn}:username::" },
      { name = "PGPASSWORD", valueFrom = "${aws_db_instance.this.master_user_secret[0].secret_arn}:password::" },
      { name = "ORDERS_DB_PASSWORD", valueFrom = "${aws_secretsmanager_secret.service["order"].arn}:db_password::" },
      { name = "INVENTORY_DB_PASSWORD", valueFrom = "${aws_secretsmanager_secret.service["inventory"].arn}:db_password::" },
    ]

    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = aws_cloudwatch_log_group.db_init.name
        awslogs-region        = data.aws_region.current.region
        awslogs-stream-prefix = "db-init"
      }
    }
  }])
}

# Runs the task and fails the apply if the databases could not be prepared. It runs again whenever
# the script, the instance or a password changes. Needs the AWS CLI and a POSIX shell.
resource "terraform_data" "db_init" {
  triggers_replace = [
    filesha256("${path.module}/db-init.sh"),
    aws_db_instance.this.id,
    sha256(random_password.orders_db.result),
    sha256(random_password.inventory_db.result),
  ]

  provisioner "local-exec" {
    interpreter = var.local_exec_interpreter
    command     = <<-EOT
      set -eu
      echo "Preparing the databases with a one-off ECS task..."
      task_arn=$(aws ecs run-task \
        --cluster "$CLUSTER" \
        --task-definition "$TASK_DEFINITION" \
        --launch-type FARGATE \
        --network-configuration "awsvpcConfiguration={subnets=[$SUBNETS],securityGroups=[$SECURITY_GROUP],assignPublicIp=ENABLED}" \
        --query 'tasks[0].taskArn' --output text)
      if [ -z "$task_arn" ] || [ "$task_arn" = "None" ]; then
        echo "ECS refused to start the task" >&2
        exit 1
      fi
      aws ecs wait tasks-stopped --cluster "$CLUSTER" --tasks "$task_arn"
      exit_code=$(aws ecs describe-tasks --cluster "$CLUSTER" --tasks "$task_arn" \
        --query 'tasks[0].containers[0].exitCode' --output text)
      if [ "$exit_code" != "0" ]; then
        reason=$(aws ecs describe-tasks --cluster "$CLUSTER" --tasks "$task_arn" \
          --query 'tasks[0].[stoppedReason,containers[0].reason]' --output text)
        echo "The database task failed (exit code: $exit_code): $reason" >&2
        echo "Its output is in the CloudWatch log group $LOG_GROUP" >&2
        exit 1
      fi
      echo "Databases are ready."
    EOT

    environment = {
      AWS_REGION         = data.aws_region.current.region
      AWS_DEFAULT_REGION = data.aws_region.current.region
      AWS_PROFILE        = var.aws_profile
      CLUSTER            = var.cluster_arn
      TASK_DEFINITION    = aws_ecs_task_definition.db_init.arn
      SUBNETS            = join(",", var.task_subnet_ids)
      SECURITY_GROUP     = var.task_security_group_id
      LOG_GROUP          = aws_cloudwatch_log_group.db_init.name
    }
  }

  depends_on = [
    aws_db_instance.this,
    aws_secretsmanager_secret_version.service,
    aws_iam_role_policy.db_init_secrets,
    aws_iam_role_policy_attachment.db_init_execution,
  ]
}
