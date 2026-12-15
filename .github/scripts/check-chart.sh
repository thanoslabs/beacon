#!/usr/bin/env bash
# Checks the Helm chart in charts/beacon.
#
#   check-chart.sh lint      lints and renders it, and checks what it refuses
#   check-chart.sh install   installs it on a throwaway kind cluster with the
#                            image of this checkout: it starts, takes an
#                            alert, is upgraded, keeps running when an upgrade
#                            brings a configuration that is not valid, and
#                            reloads on a signal. Needs Docker.
#
# The cluster has a kubeconfig of its own and is deleted at the end, so
# nothing of the clusters you use is touched.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
chart=charts/beacon
work="$(mktemp -d)"
cluster=beacon-chart-check
ns=beacon

fail() {
  echo "::error::$1"
  exit 1
}

# The values of a small install: the configuration of the quickstart, and
# the Secrets that install() creates.
values=(
  --set database.existingSecret=beacon-database
  --set secrets.existingSecret=beacon-secrets
  --set-file 'config.files.beacon\.yaml=examples/quickstart/beacon.yaml'
)
everything=(
  --set ingress.enabled=true --set 'ingress.hosts={beacon.example.com}' --set ingress.className=nginx
  --set monitoring.serviceMonitor.enabled=true --set monitoring.serviceMonitor.tokenSecret.name=beacon-secrets
  --set monitoring.prometheusRule.enabled=true --set monitoring.dashboard.enabled=true
  --set secrets.existingFileSecret=beacon-files --set database.maxConns=5
)

lint() {
  trap 'rm -rf "$work"' EXIT
  helm lint --strict "$chart" "${values[@]}"
  helm lint --strict "$chart" "${values[@]}" "${everything[@]}"
  # refuses <what the error says> <flags>...
  refuses() {
    local want="$1"
    shift
    if helm template beacon "$chart" "$@" > "$work/output" 2>&1; then fail "the chart renders with: $*"; fi
    grep --fixed-strings --quiet -- "$want" "$work/output" || { cat "$work/output"; fail "the chart does not say '$want'"; }
    echo "ok    refused: $want"
  }
  refuses "database.existingSecret is required" --set-string 'config.files.beacon\.yaml=x'
  refuses "Beacon needs a configuration" --set database.existingSecret=db
  refuses "not both" "${values[@]}" --set config.existingConfigMap=mine
  refuses "ingress.hosts needs at least one host" "${values[@]}" --set ingress.enabled=true
  # A secret has no place in the values.
  refuses "additional properties 'url' not allowed" "${values[@]}" --set database.url=postgres://u:p@h/d
  local name
  for name in BEACON_DATABASE_URL BEACON_METRICS_TOKEN; do
    refuses "missing property 'valueFrom'" "${values[@]}" --set "extraEnv[0].name=$name" --set "extraEnv[0].value=secret"
  done
  helm template beacon "$chart" "${values[@]}" --set 'extraEnv[0].name=BEACON_METRICS_TOKEN' \
    --set 'extraEnv[0].valueFrom.secretKeyRef.name=mine' --set 'extraEnv[0].valueFrom.secretKeyRef.key=token' > /dev/null
  # Helm rounds the numbers of YAML: a configuration has to be text, and then
  # arrives as it was written.
  printf 'config: {files: {beacon.yaml: {channel: 1098765432109876543}}}\n' > "$work/yaml.yaml"
  refuses "want string" --set database.existingSecret=db --values "$work/yaml.yaml"
  printf 'config:\n  files:\n    beacon.yaml: |\n      channel: 1098765432109876543\n' > "$work/text.yaml"
  helm template beacon "$chart" --set database.existingSecret=db --values "$work/text.yaml" > "$work/output"
  grep --quiet 'channel: 1098765432109876543$' "$work/output" || fail "the chart changes the configuration"

  # The package holds the rules and the dashboard themselves, not links.
  helm package "$chart" --destination "$work" --version 1.2.3 --app-version 1.2.3 > /dev/null
  helm template beacon "$work/beacon-1.2.3.tgz" "${values[@]}" "${everything[@]}" > "$work/rendered.yaml"
  grep --quiet 'image: "ghcr.io/thanoslabs/beacon:1.2.3"' "$work/rendered.yaml" || fail "the chart does not install the image of its own version"
  local want got
  want="$(grep -c '^      - alert:' dev/prometheus/beacon-alerts.yml)"
  got="$(grep -c '^ *- alert:' "$work/rendered.yaml")"
  test "$want" = "$got" || fail "the package has $got of $want alerting rules"
  echo "ok    the package holds $got alerting rules and the dashboard"
  # What makes the replicas differ in the instance alone; the unit tests of
  # the rules show what happens otherwise.
  grep --quiet 'regex: pod|service$' "$work/rendered.yaml" || fail "the ServiceMonitor keeps the label pod"
  grep --after-context 1 'targetLabel: release$' "$work/rendered.yaml" | grep --quiet 'replacement: beacon$' || fail "the ServiceMonitor does not name the release"
}

install() {
  local postgres operator
  export KUBECONFIG="$work/kubeconfig"
  postgres="$(sed -n 's/^ *image: \(postgres:.*\)$/\1/p' compose.yaml)"
  # renovate: datasource=github-releases depName=prometheus-operator/prometheus-operator
  operator=v0.96.0
  cleanup() {
    local code=$?
    if [ "$code" -ne 0 ]; then
      kubectl --namespace "$ns" get pods,events || true
      kubectl --namespace "$ns" logs --selector app.kubernetes.io/name=beacon --tail 40 || true
    fi
    kind delete cluster --name "$cluster" --kubeconfig "$KUBECONFIG" || true
    rm -rf "$work"
  }
  trap cleanup EXIT

  kind create cluster --name "$cluster" --kubeconfig "$KUBECONFIG" --wait 180s
  # Every pod watches files, and a machine that runs other clusters can be
  # out of watches. What this check does not need goes, and a cluster whose
  # Services do not work fails here rather than later and less clearly.
  kubectl --namespace local-path-storage delete deployment local-path-provisioner
  kubectl --namespace kube-system scale deployment coredns --replicas 1
  kubectl --namespace kube-system delete pod --selector k8s-app=kube-proxy
  kubectl --namespace kube-system rollout status daemonset/kube-proxy --timeout 120s \
    || fail "kube-proxy does not run; if its log says 'too many open files', raise fs.inotify.max_user_instances"
  kubectl --namespace kube-system rollout status deployment/coredns --timeout 120s
  docker build --tag beacon:chart-check .
  kind load docker-image beacon:chart-check --name "$cluster"
  for crd in servicemonitors prometheusrules; do
    kubectl create --filename "https://raw.githubusercontent.com/prometheus-operator/prometheus-operator/$operator/example/prometheus-operator-crd/monitoring.coreos.com_$crd.yaml"
  done
  kubectl create namespace "$ns"
  kubectl config set-context --current --namespace "$ns" > /dev/null

  # An external Postgres, as far as the chart knows. Throwaway credentials.
  kubectl create deployment postgres --image "$postgres" --port 5432 --dry-run=client --output yaml \
    | kubectl set env --local --filename - --output yaml POSTGRES_USER=beacon POSTGRES_PASSWORD=beacon POSTGRES_DB=beacon \
    | kubectl create --filename -
  kubectl expose deployment postgres
  kubectl create secret generic beacon-database --from-literal BEACON_DATABASE_URL='postgres://beacon:beacon@postgres:5432/beacon?sslmode=disable'
  # The hash is the published one of compose.yaml.
  # shellcheck disable=SC2016
  kubectl create secret generic beacon-secrets --from-literal BEACON_SOURCE_TOKEN=ci-only-source-token-0123456789 \
    --from-literal BEACON_METRICS_TOKEN=ci-only-metrics-token-0123456789 \
    --from-literal BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH='$2a$12$AxLH.cSYxO4J7BQSRKiZceiSKU7VLV8.WPzpFtwpkCgeMoYxt8AiW'
  kubectl create secret generic beacon-files --from-literal example=unused
  kubectl rollout status deployment/postgres --timeout 180s

  local image=(--set image.repository=beacon --set image.tag=chart-check --set image.pullPolicy=Never)
  beacon() { kubectl exec deployment/beacon -- "$@"; }
  # alone <n> waits until the n pods of the last rollout are the only ones:
  # an old pod that is still stopping can be the one that is asked.
  alone() {
    for _ in $(seq 1 90); do
      if [ "$(kubectl get pods --selector app.kubernetes.io/name=beacon --output name | wc -l)" -eq "$1" ]; then return; fi
      sleep 1
    done
    fail "pods of an earlier rollout are still there"
  }

  echo "== install"
  helm install beacon "$chart" "${values[@]}" "${everything[@]}" "${image[@]}" --wait --timeout 180s
  helm test beacon
  beacon beacon test-alert
  test "$(beacon id -u)" != "0" || fail "the pod runs as root"
  kubectl get ingress/beacon servicemonitor/beacon prometheusrule/beacon configmap/beacon-dashboard

  echo "== upgrade: a changed configuration and a second replica"
  sed 's/name: default$/name: renamed/' examples/quickstart/beacon.yaml > "$work/changed.yaml"
  if cmp --silent examples/quickstart/beacon.yaml "$work/changed.yaml"; then fail "the example has no source to rename"; fi
  helm upgrade beacon "$chart" "${values[@]}" "${image[@]}" --set replicaCount=2 --set-file "config.files.beacon\.yaml=$work/changed.yaml" --wait --timeout 180s
  alone 2
  helm test beacon
  beacon grep -q 'name: renamed' /etc/beacon/beacon.yaml || fail "the pods have the old configuration"

  echo "== upgrade: a configuration that is not valid"
  printf 'sources: [{name: broken}]\n' > "$work/broken.yaml"
  if helm upgrade beacon "$chart" "${values[@]}" "${image[@]}" --set replicaCount=2 --set-file "config.files.beacon\.yaml=$work/broken.yaml" --wait --timeout 30s; then
    fail "the upgrade to a broken configuration succeeded"
  fi
  kubectl get pods
  available() { kubectl get deployment/beacon --output 'jsonpath={.status.availableReplicas}'; }
  test "$(available)" = "2" || fail "the broken configuration took replicas away"
  # What the guide says to look at before a configuration is deleted.
  local in_use
  in_use="$(kubectl get pods --selector app.kubernetes.io/instance=beacon \
    --output 'jsonpath={range .items[*]}{.metadata.name}{" "}{.spec.volumes[?(@.name=="config")].configMap.name}{"\n"}{end}')"
  echo "$in_use"
  test "$(echo "$in_use" | awk '{print $2}' | sort -u | wc -l)" -eq 2 || fail "the guide's command does not show the old and the broken configuration"
  # An old pod that goes away now is replaced by one with the old files.
  local old
  old="$(kubectl get pods --selector app.kubernetes.io/name=beacon --no-headers | awk '$2 == "1/1" {print $1; exit}')"
  kubectl delete pod "$old" --wait
  for _ in $(seq 1 90); do
    if [ "$(available)" = "2" ]; then break; fi
    sleep 1
  done
  kubectl get pods
  test "$(available)" = "2" || fail "an old pod that restarts does not come back after a broken upgrade"
  helm rollback beacon --wait --timeout 180s
  helm test beacon
  beacon grep -q 'name: renamed' /etc/beacon/beacon.yaml || fail "the rollback did not bring the configuration back"

  echo "== upgrade: back to the first configuration, whose ConfigMap is still there"
  helm upgrade beacon "$chart" "${values[@]}" "${image[@]}" --set replicaCount=2 --wait --timeout 180s
  alone 2
  beacon grep -q 'name: default$' /etc/beacon/beacon.yaml || fail "the pods do not have the first configuration"
  local configurations=(--selector app.kubernetes.io/instance=beacon,app.kubernetes.io/component=configuration)
  test "$(kubectl get configmaps "${configurations[@]}" --output name | wc -l)" -eq 3 || fail "an earlier configuration is gone"

  echo "== migrate before an upgrade, as the guide says, in a namespace that enforces the restricted level"
  kubectl create namespace strict
  kubectl label namespace strict pod-security.kubernetes.io/enforce=restricted
  kubectl --namespace strict create secret generic beacon-database --from-literal BEACON_DATABASE_URL="postgres://beacon:beacon@postgres.$ns:5432/beacon?sslmode=disable"
  sed -n "/<<'YAML'\$/,/^ *YAML\$/p" docs/kubernetes.md | sed -e '1d;$d' -e 's|image: .*|image: beacon:chart-check|' | kubectl --namespace strict create --filename -
  if ! kubectl --namespace strict wait --for condition=complete --timeout 120s job/beacon-migrate; then
    kubectl --namespace strict get events
    kubectl --namespace strict logs job/beacon-migrate
    fail "the Job of the guide does not complete"
  fi

  echo "== reload: a ConfigMap of the operator's own, and a signal"
  kubectl create configmap mine --from-file "beacon.yaml=$work/changed.yaml"
  helm upgrade beacon "$chart" --set database.existingSecret=beacon-database --set secrets.existingSecret=beacon-secrets \
    --set config.existingConfigMap=mine "${image[@]}" --wait --timeout 180s
  alone 1
  kubectl create configmap mine --from-file beacon.yaml=examples/quickstart/beacon.yaml --dry-run=client --output yaml | kubectl replace --filename -
  for _ in $(seq 1 150); do
    if beacon grep -q 'name: default$' /etc/beacon/beacon.yaml; then break; fi
    sleep 1
  done
  beacon kill -HUP 1
  for _ in $(seq 1 30); do
    if kubectl logs deployment/beacon | grep '"msg":"configuration reloaded"'; then
      helm uninstall beacon --wait
      # The configurations stay, and the guide says how to remove them.
      kubectl delete configmaps "${configurations[@]}"
      return
    fi
    sleep 1
  done
  fail "Beacon did not reload after the signal"
}

case "${1:-}" in
  lint) lint ;;
  install) install ;;
  *)
    echo "usage: $0 lint|install" >&2
    exit 2
    ;;
esac
