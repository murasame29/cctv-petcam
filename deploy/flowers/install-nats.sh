#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
[[ "$(kubectl config current-context)" == admin@flowers ]] || exit 1
kubectl create namespace petcam --dry-run=client -o yaml | kubectl apply -f -
if [[ -z "$(kubectl -n petcam get secret petcam-nats-client --ignore-not-found -o name)" ]]; then
  openssl rand -hex 32 | tr -d '\n' | kubectl -n petcam create secret generic petcam-nats-client --from-file=token=/dev/stdin
fi
kubectl apply -f nats-policy.yaml
helm upgrade --install petcam-nats nats --repo https://nats-io.github.io/k8s/helm/charts/ \
  --version 2.15.4 -n petcam -f nats.yaml --wait --timeout 4m
