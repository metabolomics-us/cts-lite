#!/usr/bin/env bash
# Build the ClassyFire sidecar image, run the smoke test inside it, and push it to ECR
#
#   ./classyfire/build-push.sh             build, test, push
#   ./classyfire/build-push.sh --no-push   build and test only
#
# Needs docker, and the push needs the aws CLI and credentials

set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REGION="us-west-2"
REGISTRY="702514165722.dkr.ecr.${REGION}.amazonaws.com"
REPO="${REGISTRY}/cts-lite/classyfire"
PLATFORM="linux/amd64"

push=1
case "${1:-}" in
  "") ;;
  --no-push) push=0 ;;
  *) echo "usage: $0 [--no-push]" >&2; exit 2 ;;
esac

# The image tag is the wheel's version, read from its file name
shopt -s nullglob
wheels=("$DIR"/wheel/classyfire-*.whl)
if [ "${#wheels[@]}" -ne 1 ]; then
  echo "expected exactly one classyfire wheel in $DIR/wheel, found ${#wheels[@]}" >&2
  exit 1
fi
version="$(basename "${wheels[0]}")"
version="${version#classyfire-}"
version="${version%%-*}"
image="cts-lite-classyfire:${version}"

echo "building $image for $PLATFORM"
docker build --platform "$PLATFORM" -t "$image" "$DIR"

# The server binds 127.0.0.1 inside the container, so the test runs there too
container="cts-lite-classyfire-smoke-$$"
trap 'docker rm -f "$container" >/dev/null 2>&1 || true' EXIT
docker run -d --platform "$PLATFORM" --name "$container" "$image" >/dev/null
echo "running the smoke test"
if ! docker exec "$container" python smoke_test.py; then
  echo "smoke test failed, container log:" >&2
  docker logs "$container" >&2
  exit 1
fi

if [ "$push" -eq 0 ]; then
  echo "built and tested $image, not pushed"
  exit 0
fi

aws ecr get-login-password --region "$REGION" | docker login --username AWS --password-stdin "$REGISTRY"
for tag in "$version" latest; do
  docker tag "$image" "$REPO:$tag"
  docker push "$REPO:$tag"
done
echo "pushed $REPO:$version and $REPO:latest"
