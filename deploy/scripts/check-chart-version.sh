#!/usr/bin/env bash
# Checks that the Helm chart's version and appVersion follow the release, so
# a default `helm install` pulls the image of this release (and the matching
# hangar-scanner image) rather than an old one.
#
#   deploy/scripts/check-chart-version.sh v0.1.9   # the release workflow: must equal the tag
#   deploy/scripts/check-chart-version.sh          # locally (make chart-version-check)
#
# With a tag, version and appVersion must both equal it (without the "v").
# Without one, the tag on HEAD is used when there is one; otherwise both must
# be equal and not older than the newest v* tag reachable from HEAD.

set -euo pipefail

chart=$(cd "$(dirname "${BASH_SOURCE[0]}")/../helm/hangar" && pwd)/Chart.yaml

die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

# field NAME: the top-level NAME of Chart.yaml without quotes.
field() {
	awk -v k="$1" '$1 == k ":" { v = $2; gsub(/["'\'']/, "", v); print v; exit }' "$chart"
}

version=$(field version)
app=$(field appVersion)
[[ -n "$version" && -n "$app" ]] || die "$chart has no version or appVersion"
[[ "$version" == "$app" ]] ||
	die "$chart: version $version and appVersion $app differ; set both to the release version"

# The web UI's package.json carries the same version, so npm output and
# bundle metadata do not say 0.0.0.
web=$(cd "$(dirname "$chart")/../../../web" && pwd)/package.json
webv=$(awk -F'"' '$2 == "version" { print $4; exit }' "$web")
[[ "$webv" == "$app" ]] ||
	die "$web: version $webv differs from the chart's $app; set it to \"$app\" (and run npm install to update package-lock.json)"

# Artifact Hub's image list names the images of this release, and the
# Trivy image the values pin.
for img in hangar hangar-scanner; do
	grep -q "image: ghcr.io/ismoilovdevml/$img:$app\$" "$chart" ||
		die "$chart: the artifacthub.io/images entry of $img is not ghcr.io/ismoilovdevml/$img:$app"
done
values=$(dirname "$chart")/values.yaml
trivy=$(awk '/repository: aquasec\/trivy/ { getline; while ($1 != "tag:") getline; print $2; exit }' "$values")
grep -q "image: aquasec/trivy:$trivy\$" "$chart" ||
	die "$chart: the artifacthub.io/images entry of trivy is not aquasec/trivy:$trivy (values.yaml)"

tag=${1:-}
if [[ -z "$tag" ]]; then
	tag=$(git describe --tags --exact-match --match 'v[0-9]*' HEAD 2>/dev/null || true)
fi
if [[ -n "$tag" ]]; then
	want=${tag#v}
	[[ "$app" == "$want" ]] ||
		die "$chart: appVersion $app does not match the release $tag; set version and appVersion to \"$want\""
	echo "chart version: $app matches $tag"
	exit 0
fi

latest=$(git describe --tags --abbrev=0 --match 'v[0-9]*' HEAD 2>/dev/null || true)
if [[ -z "$latest" ]]; then
	echo "chart version: $app (no release tag reachable from HEAD to compare with)"
	exit 0
fi
latest=${latest#v}
oldest=$(printf '%s\n%s\n' "$app" "$latest" | sort -V | head -n 1)
if [[ "$app" != "$latest" && "$oldest" == "$app" ]]; then
	die "$chart: appVersion $app is older than the latest release v$latest; set version and appVersion to the next release"
fi
echo "chart version: $app (latest release v$latest)"
