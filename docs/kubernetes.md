---
title: Kubernetes
tags: [operations, kubernetes, helm]
date: 2026-12-15
---

A Helm chart installs Beacon on Kubernetes 1.25 or later. It brings a Deployment with probes, a Service, an optional Ingress, and what a Prometheus Operator and a Grafana need to watch Beacon.

It does not bring Postgres, and it never asks for a secret: you create the Secrets, and give the chart their names.

## Before you start

**A Postgres.** Beacon keeps everything in it, so choose one that is backed up:

- A managed one: Amazon RDS or Aurora, Google Cloud SQL, Azure Database for PostgreSQL, or what your provider has.
- An operator in the cluster: [CloudNativePG](https://cloudnative-pg.io/), or the [Zalando](https://github.com/zalando/postgres-operator) or [Crunchy Data](https://github.com/CrunchyData/postgres-operator) operator. They write the connection string or its parts into a Secret.
- One that you run already. Beacon needs a database and a role that owns it.

**A configuration**, such as [`examples/quickstart/beacon.yaml`](https://github.com/thanoslabs/beacon/blob/main/examples/quickstart/beacon.yaml) to begin with. [[configuration]] describes the files. Check it first: `beacon validate --config beacon.yaml`.

## Install

1. Create the namespace and a Secret with the connection string.

   ```sh
   kubectl create namespace beacon
   kubectl --namespace beacon create secret generic beacon-database \
     --from-literal BEACON_DATABASE_URL='postgres://user:password@host:5432/beacon?sslmode=require'
   ```

2. Create a Secret with what the configuration refers to as `{env: NAME}`. Each key becomes an environment variable. For the example these are two:

   ```sh
   kubectl --namespace beacon create secret generic beacon-secrets \
     --from-literal BEACON_SOURCE_TOKEN="$(openssl rand -hex 32)" \
     --from-literal BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH='<the output of beacon hash-password>'
   ```

3. Install the chart, with the version of the release you want.

   ```sh
   helm install beacon oci://ghcr.io/thanoslabs/charts/beacon --version X.Y.Z \
     --namespace beacon \
     --set database.existingSecret=beacon-database \
     --set secrets.existingSecret=beacon-secrets \
     --set-file 'config.files.beacon\.yaml=beacon.yaml'
   ```

4. See that it runs, and send a test alert.

   ```sh
   kubectl --namespace beacon rollout status deployment/beacon
   helm --namespace beacon test beacon
   kubectl --namespace beacon exec deployment/beacon -- beacon test-alert
   ```

A pod that does not start says why in its log: `kubectl --namespace beacon logs deployment/beacon`.

A version of the chart installs the same version of Beacon. [`values.yaml`](https://github.com/thanoslabs/beacon/blob/main/charts/beacon/values.yaml) lists every value, or `helm show values oci://ghcr.io/thanoslabs/charts/beacon --version X.Y.Z`. Keep yours in a file, and use `--values my-values.yaml` in place of the `--set` flags.

### Make it reachable

People, Slack and Discord reach Beacon at the address in `auth.public_url` of the configuration:

```yaml
ingress:
  enabled: true
  className: nginx
  hosts: [beacon.example.com]
  tls:
    - secretName: beacon-tls
      hosts: [beacon.example.com]
```

With a gateway or a load balancer of your own, leave the Ingress off and send traffic to the Service, port 8080.

### Secrets in files

A Secret can also be mounted, at `/etc/beacon-secrets`, for references such as `{file: /etc/beacon-secrets/slack-bot-token}`:

```yaml
secrets:
  existingFileSecret: beacon-secret-files
```

Beacon reads such a file again on a reload. A secret from an environment variable is read only when the process starts, so after a change run `kubectl --namespace beacon rollout restart deployment/beacon`.

## Change the configuration

**With `config.files`**, run `helm upgrade` with the changed file. The chart starts new pods with it and stops the old ones once the new ones are ready. A configuration that is not valid never becomes ready, so the old pods go on as before. Add `--wait`, so that Helm tells you, and `helm rollback beacon` takes the change back.

**With a ConfigMap of your own** (`config.existingConfigMap`), the chart does not see its content change. Either restart the pods with `kubectl rollout restart`, or let them reload without a restart:

```sh
kubectl --namespace beacon get pods --selector app.kubernetes.io/name=beacon --output name \
  | xargs -I{} kubectl --namespace beacon exec {} -- kill -HUP 1
```

Wait a minute or two before you send the signal: Kubernetes takes that long to bring a changed ConfigMap into running pods, and Beacon would read the old files. The signal goes to every pod, because each reloads for itself. [[configuration#Reload without a restart]] says what a reload does and how to see its outcome.

## Upgrade Beacon

```sh
helm upgrade beacon oci://ghcr.io/thanoslabs/charts/beacon --version X.Y.Z \
  --namespace beacon --reset-then-reuse-values --wait
```

- The new pod applies the database migrations before it is ready, and the old one goes on meanwhile. Back up the database first.
- `--reset-then-reuse-values` keeps the values you gave and takes the new defaults for the rest. With a values file, give the file instead.
- **`helm rollback` does not take migrations back.** Read the notes of the releases between before you go to an older version.

## More than one replica

`replicaCount` is 1. More are safe for Beacon: its state is in Postgres, and each timer and notification is claimed there, so nothing is sent twice because two replicas run. They help when Postgres is highly available too, and need connections: each replica opens up to `database.maxConns`, and an upgrade runs one replica more for a while.

## Watch Beacon

With the [Prometheus Operator](https://prometheus-operator.dev/) and the dashboard sidecar of the Grafana chart, as in kube-prometheus-stack:

```yaml
monitoring:
  serviceMonitor:
    enabled: true
    labels: {release: kube-prometheus-stack}
  prometheusRule:
    enabled: true
    labels: {release: kube-prometheus-stack}
  dashboard:
    enabled: true
```

The labels are the ones by which your Prometheus selects its objects. The rules and the dashboard are those of [[metrics]], of the same version as Beacon. Send the alerts of these rules to a receiver that does not go through Beacon.

When the metrics ask for a token, put `BEACON_METRICS_TOKEN` into the Secret of `secrets.existingSecret`, and name that Secret in `monitoring.serviceMonitor.tokenSecret.name`.

## Remove it

`helm --namespace beacon uninstall beacon` removes what the chart made. Your Secrets and the database stay.
