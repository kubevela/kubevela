#!/usr/bin/env bash
# Adds the e2e test binary's arguments to the controller's Deployment in the chart. Edits the chart in place.
set -e
deployment=./charts/vela-core/templates/_controller_deployment.tpl
{
  echo '            - "-test.coverprofile=/workspace/data/e2e-profile.out"'
  echo '            - "__DEVEL__E2E"'
  echo '            - "-test.run=E2EMain"'
  echo '            - "-test.coverpkg=$(go list ./pkg/...| tr '"'"'\n'"'"' '"'"','"'"'| sed '"'"'s/,$//g'"'"')"'
} > tmp_add.txt
sed '/^          args:/r tmp_add.txt' "$deployment" > tmp.yaml
grep -q '__DEVEL__E2E' tmp.yaml || { echo "modify_charts.sh: no args: line in $deployment to add the e2e arguments under" >&2; exit 1; }
cat tmp.yaml
mv tmp.yaml "$deployment"
