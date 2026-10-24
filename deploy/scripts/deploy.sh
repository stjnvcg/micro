#!/usr/bin/env bash
# Ships one release to the ECS services:
#
#   1. copies the three service images, exactly as built and tested by CI (same digest), from the
#      GitHub Container Registry to ECR (skipped for an image that is already there);
#   2. registers a new task definition revision per service that differs from the latest one only
#      in the image, so settings changed by Terraform are picked up too;
#   3. moves each service to its revision (starting it at one task if it was scaled to zero);
#   4. waits until every service has really rolled out the new revision, and fails if ECS rolled it
#      back (the circuit breaker does so quietly, and the service then looks "stable" on the old image);
#   5. checks the public API.
#
# Needs: aws, jq, curl, docker with buildx; credentials for a role that may do the above.
#
# Environment (required):
#   AWS_REGION     region of the services
#   ECS_CLUSTER    cluster name
#   NAME_PREFIX    prefix of services, task families and ECR repositories ("micro-staging")
#   SOURCE_PREFIX  image name without the service, in the source registry
#                  ("ghcr.io/owner/repo": images are <SOURCE_PREFIX>-order, ...)
#   IMAGE_TAG      tag to deploy ("sha-1a2b3c4")
#   API_ENDPOINT   public address of the API, for the final check
# Optional:
#   SERVICES                 space separated, default "order inventory notification"
#   ROLLOUT_TIMEOUT_SECONDS  default 900
#   POLL_SECONDS             default 10
set -euo pipefail

log() { printf '\n=== %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# render_task_definition IMAGE: reads a task definition (the output of
# `aws ecs describe-task-definition --query taskDefinition`) and prints the input for
# `aws ecs register-task-definition`: without the fields ECS adds itself, with the new image.
render_task_definition() {
  jq --arg image "$1" '
    del(.taskDefinitionArn, .revision, .status, .requiresAttributes, .compatibilities,
        .registeredAt, .registeredBy, .deregisteredAt)
    | .containerDefinitions |= map(.image = $image)
  '
}

# copy_images: ECR gets the images CI built and tested.
copy_images() {
  local svc repo
  for svc in $SERVICES; do
    repo="${NAME_PREFIX}-${svc}"
    if aws ecr describe-images --repository-name "$repo" --image-ids "imageTag=${IMAGE_TAG}" >/dev/null 2>&1; then
      echo "${repo}:${IMAGE_TAG} is already in ECR"
    else
      # Copies manifest and layers registry to registry; the digest does not change.
      docker buildx imagetools create --tag "${registry}/${repo}:${IMAGE_TAG}" "${SOURCE_PREFIX}-${svc}:${IMAGE_TAG}"
    fi
  done
}

# move_services: registers a revision per service and points the service at it.
move_services() {
  local svc name current rendered desired
  for svc in $SERVICES; do
    name="${NAME_PREFIX}-${svc}"

    current=$(aws ecs describe-task-definition --task-definition "$name" --query taskDefinition --output json)
    rendered=$(render_task_definition "${registry}/${name}:${IMAGE_TAG}" <<<"$current")
    new_revision[$svc]=$(aws ecs register-task-definition --cli-input-json "$rendered" \
      --query taskDefinition.taskDefinitionArn --output text)

    desired=$(aws ecs describe-services --cluster "$ECS_CLUSTER" --services "$name" \
      --query 'services[0].desiredCount' --output text)
    if [ "$desired" = "None" ] || [ "$desired" -lt 1 ]; then desired=1; fi

    aws ecs update-service --cluster "$ECS_CLUSTER" --service "$name" \
      --task-definition "${new_revision[$svc]}" --desired-count "$desired" >/dev/null
    echo "${name} -> ${new_revision[$svc]} (desired count ${desired})"
  done
}

# wait_for_rollouts: succeeds when every service runs its new revision, fails when one did not.
wait_for_rollouts() {
  local deadline=$((SECONDS + ROLLOUT_TIMEOUT_SECONDS)) pending="$SERVICES" still svc name state revision
  while [ -n "$pending" ]; do
    still=""
    for svc in $pending; do
      name="${NAME_PREFIX}-${svc}"
      # state and revision of the PRIMARY deployment: the one this release started
      read -r state revision < <(aws ecs describe-services --cluster "$ECS_CLUSTER" --services "$name" \
        --query 'services[0].deployments[?status==`PRIMARY`] | [0].[rolloutState, taskDefinition]' --output text)

      if [ "$revision" != "${new_revision[$svc]}" ]; then
        die "${name}: ECS moved the service back to ${revision}; the new revision failed and was rolled back. See the service events and the logs in CloudWatch."
      fi
      case "$state" in
        COMPLETED) echo "${name}: rolled out" ;;
        FAILED) die "${name}: the deployment failed" ;;
        *) still="$still $svc" ;;
      esac
    done
    pending=${still# }
    if [ -n "$pending" ]; then
      [ $SECONDS -lt $deadline ] || die "timed out waiting for: ${pending}"
      sleep "$POLL_SECONDS"
    fi
  done
}

# expect_status STATUS PATH: the public API must answer PATH with STATUS (retried: a new task needs a moment).
expect_status() {
  local want=$1 path=$2 got=""
  for _ in 1 2 3 4 5 6; do
    got=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "${API_ENDPOINT%/}${path}" || true)
    if [ "$got" = "$want" ]; then
      echo "GET ${path} -> ${got}"
      return 0
    fi
    sleep "$POLL_SECONDS"
  done
  die "GET ${path} returned ${got}, expected ${want}"
}

main() {
  : "${AWS_REGION:?}" "${ECS_CLUSTER:?}" "${NAME_PREFIX:?}" "${SOURCE_PREFIX:?}" "${IMAGE_TAG:?}" "${API_ENDPOINT:?}"
  SERVICES=${SERVICES:-"order inventory notification"}
  ROLLOUT_TIMEOUT_SECONDS=${ROLLOUT_TIMEOUT_SECONDS:-900}
  POLL_SECONDS=${POLL_SECONDS:-10}

  local account_id
  account_id=$(aws sts get-caller-identity --query Account --output text)
  registry="${account_id}.dkr.ecr.${AWS_REGION}.amazonaws.com"
  declare -gA new_revision=()

  log "Logging in to ECR"
  aws ecr get-login-password --region "$AWS_REGION" \
    | docker login --username AWS --password-stdin "$registry" >/dev/null

  log "Copying the images to ECR"
  copy_images

  log "Registering task definitions and moving the services"
  move_services

  log "Waiting for the rollouts"
  wait_for_rollouts

  # A request without a token must be refused by the gateway: that proves the route, the authorizer
  # and the integration are in place. A path that is not a route must not exist at all.
  log "Checking the public API"
  expect_status 401 /orders
  expect_status 404 /readyz

  log "Deployed ${IMAGE_TAG}"
}

# Run only when executed, not when sourced by the tests.
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
