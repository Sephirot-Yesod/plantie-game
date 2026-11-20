#!/usr/bin/env bash
# Deploys the plantemoji test environment to Google Cloud: the API (built with developer
# tools and simulated hardware) and the web simulator on Cloud Run, PostgreSQL on Cloud SQL,
# a bucket for profile pictures. See doc/DEPLOY.gcp.md.
#
#   infra/gcp/deploy.sh infra/gcp/plantie-game-dev.env             everything that is missing, then a release
#   STAGE=foundation infra/gcp/deploy.sh <env file>                project resources only
#   STAGE=release    infra/gcp/deploy.sh <env file>                build, migrate, deploy
#   STAGE=public     infra/gcp/deploy.sh <env file>                open the two services to the internet
#   STAGE=private    infra/gcp/deploy.sh <env file>                close them again
#   STAGE=mail-check infra/gcp/deploy.sh <env file>                can the deployed server reach the mail provider?
#   STAGE=status     infra/gcp/deploy.sh <env file>                where things stand
#
# Every step looks before it creates, so the script can be run again at any time.
# The project is always named explicitly: the gcloud default project is never used or changed.
# Secrets are generated here, go straight into Secret Manager and are never printed.
set -euo pipefail

ENV_FILE="${1:?usage: infra/gcp/deploy.sh <env file>   (see infra/gcp/plantie-game-dev.env)}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# shellcheck disable=SC1090
set -a; source "$ENV_FILE"; set +a
: "${GCP_PROJECT_ID:?}" "${GCP_REGION:?}" "${ENV_NAME:?}"
STAGE="${STAGE:-all}"

SQL_INSTANCE="${ENV_NAME}-pg"
SQL_TIER="${SQL_TIER:-db-f1-micro}"
SQL_VERSION="${SQL_VERSION:-POSTGRES_18}"
DB_NAME="${DB_NAME:-plantie_game}"
DB_USER="${DB_USER:-plantie}"
REPO="${AR_REPOSITORY:-plantie-game}"
BUCKET="${MEDIA_BUCKET:-${GCP_PROJECT_ID}-media}"
BUILD_BUCKET="${GCP_PROJECT_ID}-build"
SERVER="${ENV_NAME}-server"
WEB="${ENV_NAME}-web"
MIGRATE="${ENV_NAME}-migrate"
REGISTRY="${GCP_REGION}-docker.pkg.dev/${GCP_PROJECT_ID}/${REPO}"
TOPIC_PREFIX="${AWS_IOT_TOPIC_PREFIX:-plantemoji-dev}"
MAIL_DRIVER="${MAIL_DRIVER:-log}"
MAIL_FROM="${MAIL_FROM:-plantemoji <no-reply@plantemoji.local>}"
MAIL_DAILY_LIMIT="${MAIL_DAILY_LIMIT:-200}"

sa() { echo "${ENV_NAME}-$1@${GCP_PROJECT_ID}.iam.gserviceaccount.com"; }
secret() { echo "${ENV_NAME}-$1"; }

log() { printf '\n== %s\n' "$*"; }
# gcloud prints a hint about environment tags for every project without one; it is noise here.
gc() { gcloud --project "$GCP_PROJECT_ID" --quiet "$@" 2> >(grep -v -E "lacks an 'environment' tag|resource-manager tags bindings|designate_project_environments" >&2); }
exists() { "$@" >/dev/null 2>&1; }

PROJECT_NUMBER="$(gcloud projects describe "$GCP_PROJECT_ID" --format='value(projectNumber)' 2>/dev/null || true)"
url_of() { echo "https://$1-${PROJECT_NUMBER}.${GCP_REGION}.run.app"; }

# ---- project ---------------------------------------------------------------------------------

project() {
  log "project $GCP_PROJECT_ID"
  if [[ -z "$PROJECT_NUMBER" ]]; then
    : "${ORGANIZATION_ID:?the project does not exist yet: set ORGANIZATION_ID and BILLING_ACCOUNT_ID to create it}"
    gcloud projects create "$GCP_PROJECT_ID" --organization "$ORGANIZATION_ID" --name "${PROJECT_NAME:-$GCP_PROJECT_ID}"
    PROJECT_NUMBER="$(gcloud projects describe "$GCP_PROJECT_ID" --format='value(projectNumber)')"
  fi
  if [[ "$(gcloud billing projects describe "$GCP_PROJECT_ID" --format='value(billingEnabled)')" != "True" ]]; then
    : "${BILLING_ACCOUNT_ID:?billing is not enabled on the project: set BILLING_ACCOUNT_ID}"
    gcloud billing projects link "$GCP_PROJECT_ID" --billing-account "$BILLING_ACCOUNT_ID" >/dev/null
  fi
  gc services enable run.googleapis.com sqladmin.googleapis.com artifactregistry.googleapis.com cloudbuild.googleapis.com \
    secretmanager.googleapis.com storage.googleapis.com iam.googleapis.com iamcredentials.googleapis.com logging.googleapis.com \
    cloudresourcemanager.googleapis.com orgpolicy.googleapis.com
}

# ---- foundation: what changes rarely ---------------------------------------------------------

service_account() {
  exists gc iam service-accounts describe "$(sa "$1")" || gc iam service-accounts create "${ENV_NAME}-$1" --display-name "$2" >/dev/null
}

# project_role ACCOUNT ROLE. A service account that was just created takes a moment to be
# usable in a policy, so this tries for a while.
project_role() {
  local attempt
  for attempt in 1 2 3 4 5 6 7 8 9 10 11 12; do
    if gc projects add-iam-policy-binding "$GCP_PROJECT_ID" --member "serviceAccount:$(sa "$1")" --role "$2" --condition None >/dev/null 2>&1; then
      return 0
    fi
    sleep 5
  done
  echo "could not give $2 to $(sa "$1")" >&2
  return 1
}

# new_secret NAME: creates the secret from standard input unless it already exists.
new_secret() {
  if exists gc secrets describe "$(secret "$1")"; then cat >/dev/null; return 0; fi
  gc secrets create "$(secret "$1")" --replication-policy automatic --data-file=- >/dev/null
}

random() { openssl rand -hex "$1" | tr -d '\n'; }

foundation() {
  log "service accounts"
  service_account server "plantemoji API (Cloud Run)"
  service_account web "plantemoji simulator (Cloud Run)"
  service_account build "plantemoji image builds (Cloud Build)"
  service_account uploader "plantemoji profile pictures (HMAC key)"
  project_role server roles/cloudsql.client
  project_role build roles/logging.logWriter

  log "image registry"
  exists gc artifacts repositories describe "$REPO" --location "$GCP_REGION" ||
    gc artifacts repositories create "$REPO" --location "$GCP_REGION" --repository-format docker --description "plantemoji images" >/dev/null
  gc artifacts repositories add-iam-policy-binding "$REPO" --location "$GCP_REGION" --member "serviceAccount:$(sa build)" \
    --role roles/artifactregistry.writer >/dev/null
  exists gc storage buckets describe "gs://$BUILD_BUCKET" ||
    gc storage buckets create "gs://$BUILD_BUCKET" --location "$GCP_REGION" --uniform-bucket-level-access >/dev/null
  gc storage buckets add-iam-policy-binding "gs://$BUILD_BUCKET" --member "serviceAccount:$(sa build)" --role roles/storage.objectViewer >/dev/null

  log "database $SQL_INSTANCE ($SQL_VERSION, $SQL_TIER)"
  if ! exists gc sql instances describe "$SQL_INSTANCE"; then
    # Shared-core tiers exist only in the Enterprise edition. The instance has a public
    # address but no authorised network: it is reached through the Cloud SQL connector of
    # Cloud Run, which authenticates with IAM and encrypts.
    gc sql instances create "$SQL_INSTANCE" --region "$GCP_REGION" --database-version "$SQL_VERSION" --edition ENTERPRISE \
      --tier "$SQL_TIER" --storage-type SSD --storage-size 10GB --storage-auto-increase --availability-type ZONAL \
      --backup-start-time 18:00 --ssl-mode ENCRYPTED_ONLY --deletion-protection
  fi
  until [[ "$(gc sql instances describe "$SQL_INSTANCE" --format='value(state)')" == "RUNNABLE" ]]; do
    echo "   waiting for the database to be created (about ten minutes the first time)"; sleep 20
  done
  exists gc sql databases describe "$DB_NAME" --instance "$SQL_INSTANCE" || gc sql databases create "$DB_NAME" --instance "$SQL_INSTANCE" >/dev/null
  CONNECTION="$(gc sql instances describe "$SQL_INSTANCE" --format='value(connectionName)')"

  log "secrets"
  if ! exists gc secrets describe "$(secret database-url)"; then
    # The password exists in two places only: the database and this secret.
    local password; password="$(random 24)"
    if gc sql users list --instance "$SQL_INSTANCE" --format='value(name)' | grep -qx "$DB_USER"; then
      gc sql users set-password "$DB_USER" --instance "$SQL_INSTANCE" --password "$password" >/dev/null
    else
      gc sql users create "$DB_USER" --instance "$SQL_INSTANCE" --password "$password" >/dev/null
    fi
    printf 'postgres://%s:%s@/%s?host=/cloudsql/%s' "$DB_USER" "$password" "$DB_NAME" "$CONNECTION" | new_secret database-url
    unset password
  fi
  random 32 | new_secret jwt-secret
  random 32 | new_secret app-secret
  # The tester key: what the simulator asks for before its developer tools work.
  random 16 | new_secret tester-key

  log "bucket $BUCKET for profile pictures"
  exists gc storage buckets describe "gs://$BUCKET" ||
    gc storage buckets create "gs://$BUCKET" --location "$GCP_REGION" --uniform-bucket-level-access >/dev/null
  # The server talks to the bucket through the S3-compatible interface with an HMAC key.
  gc storage buckets add-iam-policy-binding "gs://$BUCKET" --member "serviceAccount:$(sa uploader)" --role roles/storage.objectAdmin >/dev/null
  gc storage buckets add-iam-policy-binding "gs://$BUCKET" --member "serviceAccount:$(sa uploader)" --role roles/storage.legacyBucketReader >/dev/null
  if ! exists gc secrets describe "$(secret s3-secret-access-key)"; then
    local key; key="$(gc storage hmac create "$(sa uploader)" --format='value(metadata.accessId,secret)')"
    printf '%s' "${key%%[[:space:]]*}" | new_secret s3-access-key-id
    printf '%s' "${key##*[[:space:]]}" | new_secret s3-secret-access-key
    unset key
  fi

  local names="database-url jwt-secret app-secret tester-key s3-access-key-id s3-secret-access-key"
  if [[ "$MAIL_DRIVER" == brevo ]]; then
    # The key of the mail account is the one secret this script does not make: it is put
    # into Secret Manager by hand (doc/DEPLOY.gcp.md).
    exists gc secrets describe "$(secret brevo-api-key)" || {
      echo "MAIL_DRIVER=brevo needs the secret $(secret brevo-api-key) in project $GCP_PROJECT_ID" >&2
      return 1
    }
    names+=" brevo-api-key"
  fi
  for name in $names; do
    gc secrets add-iam-policy-binding "$(secret "$name")" --member "serviceAccount:$(sa server)" --role roles/secretmanager.secretAccessor >/dev/null
  done
}

# ---- release: build, migrate, deploy ----------------------------------------------------------

# submit_build CONFIG IMAGE EXTRA_SUBSTITUTIONS: starts a build and prints its id.
submit_build() {
  gc builds submit "$ROOT" --region "$GCP_REGION" --config "$ROOT/infra/gcp/$1" \
    --service-account "projects/$GCP_PROJECT_ID/serviceAccounts/$(sa build)" \
    --gcs-source-staging-dir "gs://$BUILD_BUCKET/source" \
    --substitutions "_IMAGE=$REGISTRY/$2,_TAG=$TAG$3" --async --format='value(id)'
}

wait_for_build() {
  local id="$1" name="$2" state
  while :; do
    state="$(gc builds describe "$id" --region "$GCP_REGION" --format='value(status)')"
    case "$state" in
      SUCCESS) echo "   $name image built"; return 0 ;;
      QUEUED | WORKING | PENDING) sleep 10 ;;
      *) echo "   the $name build ended as $state: gcloud builds log $id --region $GCP_REGION --project $GCP_PROJECT_ID" >&2; return 1 ;;
    esac
  done
}

server_settings() {
  CONNECTION="$(gc sql instances describe "$SQL_INSTANCE" --format='value(connectionName)')"
  # A test environment: the monitors are simulated, and nothing here reaches AWS or a real
  # device. Sign-in codes go out by e-mail when a mail account is configured (never to
  # addresses reserved for tests), and can always be read through the developer tools.
  SERVER_ENV="ENVIRONMENT=test,LOG_LEVEL=info,DEV_TOOLS_ENABLED=true,SMS_DRIVER=log"
  SERVER_ENV+=",MAIL_DRIVER=$MAIL_DRIVER,MAIL_FROM=$MAIL_FROM,MAIL_DAILY_LIMIT=$MAIL_DAILY_LIMIT"
  SERVER_ENV+=",AUTH_EMAIL_ENABLED=true,AUTH_PHONE_ENABLED=false,MIGRATE_ON_START=false,SCHEDULER_ENABLED=true"
  SERVER_ENV+=",DB_MAX_CONNS=8,TRUSTED_PROXY_HOPS=1,DEVICE_BIND_PROOF=none"
  SERVER_ENV+=",IOT_LINK=simulated,AWS_IOT_TOPIC_PREFIX=$TOPIC_PREFIX,AWS_IOT_TELEMETRY_WORKER_ENABLED=false"
  SERVER_ENV+=",AWS_IOT_DISPLAY_MQTT_PUBLISHER_ENABLED=true,AWS_IOT_BATTERY_DISPLAY_SHADOW_ENABLED=true"
  SERVER_ENV+=",AWS_IOT_BATTERY_DISPLAY_SHADOW_SCOPE=environment,AWS_IOT_BATTERY_DISPLAY_SHADOW_CONFIRM=5s"
  SERVER_ENV+=",S3_ENDPOINT=storage.googleapis.com,S3_USE_SSL=true,S3_REGION=auto,S3_BUCKET=$BUCKET"
  # Profile pictures are handed out by the API itself: the bucket stays private.
  SERVER_ENV+=",MEDIA_SERVED_BY_API=true,MEDIA_PUBLIC_BASE_URL=$(url_of "$SERVER")/media"
  SERVER_SECRETS="DATABASE_URL=$(secret database-url):latest,JWT_SECRET_KEY=$(secret jwt-secret):latest"
  SERVER_SECRETS+=",APP_SECRET=$(secret app-secret):latest,DEV_TOOLS_TOKEN=$(secret tester-key):latest"
  SERVER_SECRETS+=",S3_ACCESS_KEY_ID=$(secret s3-access-key-id):latest,S3_SECRET_ACCESS_KEY=$(secret s3-secret-access-key):latest"
  if [[ "$MAIL_DRIVER" == brevo ]]; then
    SERVER_SECRETS+=",BREVO_API_KEY=$(secret brevo-api-key):latest"
  fi
}

release() {
  TAG="${IMAGE_TAG:-$(git -C "$ROOT" rev-parse --short HEAD)-$(date -u +%Y%m%d%H%M%S)}"
  if [[ "${SKIP_BUILD:-false}" != "true" ]]; then
    log "build images ($TAG)"
    # GO_TAGS=devtools: this image carries the developer endpoints. It must never be the
    # image of a production environment.
    local server_build web_build
    server_build="$(submit_build cloudbuild.server.yaml server ",_GO_TAGS=devtools")"
    web_build="$(submit_build cloudbuild.web.yaml web ",_BACKEND_URL=$(url_of "$SERVER")")"
    wait_for_build "$server_build" server
    wait_for_build "$web_build" simulator
  fi
  server_settings

  log "migrate and seed"
  gc run jobs deploy "$MIGRATE" --region "$GCP_REGION" --image "$REGISTRY/server:$TAG" --service-account "$(sa server)" \
    --set-cloudsql-instances "$CONNECTION" --set-env-vars "$SERVER_ENV" --set-secrets "$SERVER_SECRETS" \
    --args migrate,up --max-retries 0 --task-timeout 600 >/dev/null
  gc run jobs execute "$MIGRATE" --region "$GCP_REGION" --wait >/dev/null
  gc run jobs execute "$MIGRATE" --region "$GCP_REGION" --args seed --wait >/dev/null

  # Who may call a service is not touched here: a new service starts private, and one that
  # was opened with STAGE=public stays open.
  log "deploy $SERVER"
  # One instance is plenty, and the small database allows few connections. Cloud Run may
  # still run two for a moment during a release, which is fine: what the developer tools
  # remember (clock, "sent" sign-in codes, the stand-in for AWS IoT) is in the database.
  gc run deploy "$SERVER" --region "$GCP_REGION" --image "$REGISTRY/server:$TAG" --service-account "$(sa server)" \
    --add-cloudsql-instances "$CONNECTION" --set-env-vars "$SERVER_ENV" --set-secrets "$SERVER_SECRETS" \
    --min-instances 0 --max-instances 1 --cpu 1 --memory 512Mi --concurrency 80 --timeout 60 \
    --execution-environment gen2 --ingress all >/dev/null

  log "deploy $WEB"
  gc run deploy "$WEB" --region "$GCP_REGION" --image "$REGISTRY/web:$TAG" --service-account "$(sa web)" \
    --min-instances 0 --max-instances 2 --cpu 1 --memory 512Mi --concurrency 80 --timeout 60 \
    --execution-environment gen2 --ingress all >/dev/null

  # Everything is deployed at this point; a failed mail check is reported, and is what the
  # script ends with.
  log "mail check"
  local mail_ok=true
  mail_check || mail_ok=false
  status
  "$mail_ok"
}

# mail_check: can sign-in codes go out from here? Run inside Cloud Run with the deployed
# settings (`server check-mail`): the mail provider validates the key, the sender and a
# message, and delivers nothing. A provider may accept a key from one network and refuse it
# from another, so this is checked where the server runs, not on the computer that deploys.
mail_check() {
  if [[ "$MAIL_DRIVER" != brevo ]]; then
    echo "   MAIL_DRIVER=$MAIL_DRIVER: nothing to check"
    return 0
  fi
  if gc run jobs execute "$MIGRATE" --region "$GCP_REGION" --args check-mail --wait >/dev/null 2>&1; then
    echo "   the mail provider accepted key and sender from inside Cloud Run (nothing was delivered)"
    return 0
  fi
  {
    echo "   MAIL CHECK FAILED: sign-in codes will not reach real addresses. The provider's reason is in the job's log:"
    echo "   gcloud logging read 'resource.type=\"cloud_run_job\" AND resource.labels.job_name=\"$MIGRATE\"' --project $GCP_PROJECT_ID --freshness 15m --limit 5 --format 'value(textPayload)'"
  } >&2
  return 1
}

# ---- public: open the two services to the internet -------------------------------------------

# Cloud Run asks every caller for a Google identity unless a service says otherwise. The
# usual way to open a service is to grant "allUsers" the invoker role, which this
# organisation's policy does not allow (only its own domain may appear in IAM policies).
# Cloud Run has a switch of its own for the same purpose, which the organisation permits
# (its constraint run.managed.requireInvokerIam is not enforced): the service stops
# checking the caller's identity. No organisation policy is changed.
public() {
  log "public access"
  for service in "$SERVER" "$WEB"; do
    gc run services update "$service" --region "$GCP_REGION" --no-invoker-iam-check >/dev/null
  done
  status
}

private() {
  log "private again"
  for service in "$SERVER" "$WEB"; do
    gc run services update "$service" --region "$GCP_REGION" --invoker-iam-check >/dev/null
  done
  status
}

status() {
  log "status"
  for service in "$SERVER" "$WEB"; do
    local ready public
    ready="$(gc run services describe "$service" --region "$GCP_REGION" --format='value(status.conditions[0].status)' 2>/dev/null || echo missing)"
    public="$(gc run services describe "$service" --region "$GCP_REGION" --format='value(metadata.annotations."run.googleapis.com/invoker-iam-disabled")' 2>/dev/null || true)"
    printf '%-28s ready=%-8s public=%s  %s\n' "$service" "$ready" "$([[ "$public" == true ]] && echo yes || echo no)" "$(url_of "$service")"
  done
  echo "simulator:   $(url_of "$WEB")"
  echo "API:         $(url_of "$SERVER")/api/v1   (contract: /api/v1/openapi.json)"
  echo "tester key:  gcloud secrets versions access latest --secret $(secret tester-key) --project $GCP_PROJECT_ID"
}

case "$STAGE" in
  project) project ;;
  foundation) foundation ;;
  release) release ;;
  public) public ;;
  private) private ;;
  mail-check) mail_check ;;
  status) status ;;
  all) project; foundation; release ;;
  *) echo "unknown STAGE=$STAGE (project, foundation, release, public, private, mail-check, status, all)" >&2; exit 2 ;;
esac
