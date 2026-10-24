#!/usr/bin/env bash
# Tests deploy.sh against fake `aws`, `docker` and `curl` commands, so that the logic (what is
# registered, what is rolled back, what fails) is checked without an AWS account.
#
#   docker run --rm -v "$PWD:/src" -w /src alpine sh -c 'apk add -q bash jq curl && bash deploy/scripts/test_deploy.sh'
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin"

passed=0
failed=0
check() { # check DESCRIPTION COMMAND...
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then
    passed=$((passed + 1))
    printf '  ok    %s\n' "$what"
  else
    failed=$((failed + 1))
    printf '  FAIL  %s\n' "$what"
  fi
}

# --- the fakes ------------------------------------------------------------------------------------
# They take their scenario from environment variables and record every call in $FAKE_LOG.
cat >"$work/bin/aws" <<'FAKE'
#!/usr/bin/env bash
echo "aws $*" >>"$FAKE_LOG"
args="$*"
case "$1 $2" in
  "sts get-caller-identity") echo 123456789012 ;;
  "ecr get-login-password") echo secret-password ;;
  "ecr describe-images")
    # an image is "already in ECR" when its repository is listed in FAKE_ECR_HAS
    for r in ${FAKE_ECR_HAS:-}; do
      [[ "$args" == *"--repository-name $r "* ]] && exit 0
    done
    exit 254 ;;
  "ecs describe-task-definition")
    family=${args#*--task-definition }
    family=${family%% *}
    sed "s/FAMILY/$family/g" "$FAKE_DIR/task-definition.json" ;;
  "ecs register-task-definition")
    n=$(find "$FAKE_DIR" -name 'registered-*.json' | wc -l)
    json=${args#*--cli-input-json }
    json=${json%% --query*}
    echo "$json" >"$FAKE_DIR/registered-$((n + 1)).json"
    arn="arn:aws:ecs:eu-north-1:123456789012:task-definition/$(jq -r .family <<<"$json"):$((n + 100))"
    echo "$arn" >>"$FAKE_DIR/arns"
    echo "$arn" ;;
  "ecs describe-services")
    svc=${args#*--services }
    svc=${svc%% *}
    latest=$(grep -h "task-definition/${svc}:" "$FAKE_DIR/arns" | tail -1)
    if [[ "$args" == *desiredCount* ]]; then
      if [[ "$svc" == *-order ]]; then echo 0; else echo 1; fi   # the order service starts out scaled to zero
    else
      # rollout state and task definition of the primary deployment
      case "${FAKE_ROLLOUT:-ok}" in
        ok)       echo "COMPLETED $latest" ;;
        progress) echo "IN_PROGRESS $latest" ;;
        failed)   echo "FAILED $latest" ;;
        rollback) echo "COMPLETED arn:aws:ecs:eu-north-1:123456789012:task-definition/${svc}:7" ;;
      esac
    fi ;;
  "ecs update-service") ;;
  *) echo "fake aws: unexpected call: $args" >&2; exit 99 ;;
esac
FAKE

cat >"$work/bin/docker" <<'FAKE'
#!/usr/bin/env bash
echo "docker $*" >>"$FAKE_LOG"
# `docker login --password-stdin` reads the password from a pipe: drain it, but do not log it
if [ ! -t 0 ]; then cat >/dev/null; fi
FAKE

cat >"$work/bin/curl" <<'FAKE'
#!/usr/bin/env bash
echo "curl $*" >>"$FAKE_LOG"
case "${*: -1}" in
  */orders) printf '%s' "${FAKE_ORDERS_STATUS:-401}" ;;
  */readyz) printf '%s' "${FAKE_READYZ_STATUS:-404}" ;;
  *) printf '000' ;;
esac
FAKE
chmod +x "$work"/bin/*

cat >"$work/task-definition.json" <<'JSON'
{
  "taskDefinitionArn": "arn:aws:ecs:eu-north-1:123456789012:task-definition/FAMILY:3",
  "family": "FAMILY",
  "revision": 3,
  "status": "ACTIVE",
  "requiresAttributes": [{"name": "com.amazonaws.ecs.capability.ecr-auth"}],
  "compatibilities": ["EC2", "FARGATE"],
  "registeredAt": "2026-10-23T10:00:00Z",
  "registeredBy": "arn:aws:iam::123456789012:user/someone",
  "cpu": "256",
  "memory": "512",
  "networkMode": "awsvpc",
  "requiresCompatibilities": ["FARGATE"],
  "executionRoleArn": "arn:aws:iam::123456789012:role/exec",
  "taskRoleArn": "arn:aws:iam::123456789012:role/task",
  "containerDefinitions": [{
    "name": "FAMILY",
    "image": "123456789012.dkr.ecr.eu-north-1.amazonaws.com/FAMILY:bootstrap",
    "environment": [{"name": "REDIS_TLS", "value": "true"}],
    "secrets": [{"name": "DATABASE_URL", "valueFrom": "arn:aws:secretsmanager:eu-north-1:123456789012:secret:x:database_url::"}]
  }]
}
JSON

# --- render_task_definition -----------------------------------------------------------------------
echo "render_task_definition"
# shellcheck source=deploy.sh
source "$here/deploy.sh"
rendered=$(render_task_definition "ecr.example/svc:sha-1" <"$work/task-definition.json")
has_key() { jq -e --arg k "$1" 'has($k)' <<<"$rendered" >/dev/null; }

for key in taskDefinitionArn revision status requiresAttributes compatibilities registeredAt registeredBy; do
  check "removes $key, which ECS adds itself" bash -c "! jq -e --arg k $key 'has(\$k)' <<<'$rendered' >/dev/null"
done
check "replaces the image" test "$(jq -r '.containerDefinitions[0].image' <<<"$rendered")" = "ecr.example/svc:sha-1"
check "keeps the environment" test "$(jq -r '.containerDefinitions[0].environment[0].name' <<<"$rendered")" = "REDIS_TLS"
check "keeps the secrets" test "$(jq -r '.containerDefinitions[0].secrets[0].name' <<<"$rendered")" = "DATABASE_URL"
check "keeps roles and sizes" test "$(jq -r '[.taskRoleArn, .executionRoleArn, .cpu, .memory] | join(",")' <<<"$rendered")" = "arn:aws:iam::123456789012:role/task,arn:aws:iam::123456789012:role/exec,256,512"

# --- the whole script -------------------------------------------------------------------------------
# scenario NAME [VAR=value...]: runs main in a clean state; leaves $status and $output for the checks.
scenario() {
  local name=$1
  shift
  echo "$name"
  find "$work" -name 'registered-*.json' -delete
  : >"$work/log"
  : >"$work/arns"
  set +e
  output=$(
    export PATH="$work/bin:$PATH" FAKE_LOG="$work/log" FAKE_DIR="$work"
    export AWS_REGION=eu-north-1 ECS_CLUSTER=micro-staging NAME_PREFIX=micro-staging
    export SOURCE_PREFIX=ghcr.io/acme/micro IMAGE_TAG=sha-abc1234 API_ENDPOINT=https://api.example.test
    export POLL_SECONDS=0 ROLLOUT_TIMEOUT_SECONDS=2
    for assignment in "$@"; do export "${assignment?}"; done
    main 2>&1
  )
  status=$?
  set -e
}

scenario "a clean release" FAKE_ROLLOUT=ok FAKE_ECR_HAS=micro-staging-notification
check "succeeds" test "$status" -eq 0
check "copies the order image" grep -q 'imagetools create --tag 123456789012.dkr.ecr.eu-north-1.amazonaws.com/micro-staging-order:sha-abc1234 ghcr.io/acme/micro-order:sha-abc1234' "$work/log"
check "copies the inventory image" grep -q 'imagetools create --tag .*micro-staging-inventory:sha-abc1234 ghcr.io/acme/micro-inventory:sha-abc1234' "$work/log"
check "skips an image that is already in ECR" bash -c '! grep -q "imagetools create.*micro-staging-notification" "$0"' "$work/log"
check "registers one revision per service" test "$(find "$work" -name 'registered-*.json' | wc -l)" -eq 3
check "every revision carries the new image" bash -c 'for f in "$0"/registered-*.json; do jq -e ".containerDefinitions[0].image | endswith(\":sha-abc1234\")" "$f" >/dev/null || exit 1; done' "$work"
check "starts the service that was scaled to zero" grep -q 'update-service --cluster micro-staging --service micro-staging-order .*--desired-count 1' "$work/log"
check "keeps the count of a running service" grep -q 'update-service --cluster micro-staging --service micro-staging-inventory .*--desired-count 1' "$work/log"
check "asks the API for /orders" grep -q 'api.example.test/orders' "$work/log"
check "keeps the registry password out of every command line" bash -c '! grep -q "secret-password" "$0"' "$work/log"

scenario "ECS rolled the deployment back" FAKE_ROLLOUT=rollback
check "fails" test "$status" -ne 0
check "says that the revision was rolled back" grep -q 'rolled back' <<<"$output"

scenario "the deployment failed" FAKE_ROLLOUT=failed
check "fails" test "$status" -ne 0
check "says that the deployment failed" grep -q 'deployment failed' <<<"$output"

scenario "a rollout that never finishes" FAKE_ROLLOUT=progress ROLLOUT_TIMEOUT_SECONDS=1
check "times out" test "$status" -ne 0
check "says what it was waiting for" grep -q 'timed out waiting for' <<<"$output"

scenario "the API lets a request without a token through" FAKE_ROLLOUT=ok FAKE_ORDERS_STATUS=200
check "fails the final check" test "$status" -ne 0

scenario "a path that is not a route is reachable from outside" FAKE_ROLLOUT=ok FAKE_READYZ_STATUS=200
check "fails the final check" test "$status" -ne 0

scenario "a missing setting" IMAGE_TAG=
check "refuses to run" test "$status" -ne 0

echo
echo "passed: $passed, failed: $failed"
[ "$failed" -eq 0 ]
