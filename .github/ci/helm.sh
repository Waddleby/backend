#!/usr/bin/env bash
# Both the offline checks and release use the same packager and YAML parser.
set -euo pipefail
curl --fail --silent --show-error --location --retry 3 https://get.helm.sh/helm-v3.19.2-linux-amd64.tar.gz -o "$RUNNER_TEMP/helm.tgz"
echo "2114c9dea2844dce6d0ee2d792a9aae846be8cf53d5b19dc2988b5a0e8fec26e  $RUNNER_TEMP/helm.tgz" | sha256sum --check
tar -xzf "$RUNNER_TEMP/helm.tgz" -C "$RUNNER_TEMP" linux-amd64/helm
python3 -m venv "$RUNNER_TEMP/chart-env"
"$RUNNER_TEMP/chart-env/bin/pip" install --only-binary=:all: PyYAML==6.0.5
printf '%s\n' "$RUNNER_TEMP/linux-amd64" "$RUNNER_TEMP/chart-env/bin" >> "$GITHUB_PATH"
