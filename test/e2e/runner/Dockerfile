# syntax=docker/dockerfile:1.7
#
# Every client the real-client acceptance tests (test/e2e) call, in one
# image: docker CLI with buildx, npm, pnpm, yarn, python3 (pip, venv), uv,
# poetry, hf (huggingface_hub), php with composer, ruby with gem and bundle,
# micromamba, pixi and rattler-build, R (Rscript), mlflow,
# mvn, gradle, go, helm, dotnet, cargo, crane, cosign, terraform, tofu, curl,
# wget. Not ollama: its release is 1.6 GB of
# GPU libraries; run-docker.sh lets TestOllama skip without it.
# test/e2e/run-docker.sh builds it and runs `go test -tags e2e` inside it
# against a Hangar container; the host's Docker daemon is reached through
# /var/run/docker.sock.
#
#   docker build -t hangar-e2e-runner:dev test/e2e/runner
#
# Versions are pinned by build argument; bump them together with the tests.

ARG GO_IMAGE=golang:1.27.5-bookworm
ARG NODE_IMAGE=node:26-bookworm-slim
ARG DOCKER_CLI_IMAGE=docker:28-cli
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.9.5
ARG RUBY_IMAGE=ruby:4.0.10-slim-bookworm

FROM ${NODE_IMAGE} AS node
FROM ${DOCKER_CLI_IMAGE} AS dockercli
FROM ${UV_IMAGE} AS uv
FROM ${RUBY_IMAGE} AS ruby

FROM ${GO_IMAGE}
ARG TARGETARCH
ARG HELM_VERSION=v4.3.1
ARG GRADLE_VERSION=8.14.3
ARG DOTNET_CHANNEL=10.0
ARG COSIGN_VERSION=v2.6.1
ARG CRANE_VERSION=v0.20.6
ARG PNPM_VERSION=10.20.0
ARG YARN_VERSION=1.22.22
ARG POETRY_VERSION=2.2.1
ARG ANSIBLE_CORE_VERSION=2.22.1
ARG HUGGINGFACE_HUB_VERSION=2.7.0
ARG TERRAFORM_VERSION=1.17.3
ARG TOFU_VERSION=1.13.11
ARG COMPOSER_VERSION=2.11.4

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl wget git unzip xz-utils jq \
      python3 python3-venv python3-pip \
      openjdk-17-jdk-headless maven \
      php-cli php-zip php-mbstring php-xml php-curl \
      libicu72 libyaml-0-2 libffi8 libgmp10 \
 && rm -rf /var/lib/apt/lists/*

# Node.js (npm, npx, corepack), pnpm and yarn classic.
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
 && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
 && npm install -g --no-audit --no-fund "pnpm@${PNPM_VERSION}" "yarn@${YARN_VERSION}"

# Ruby 4 with RubyGems and Bundler 4 (the compact index clients), from the
# official image built for this Debian release.
COPY --from=ruby /usr/local/bin/ruby /usr/local/bin/gem /usr/local/bin/bundle /usr/local/bin/bundler /usr/local/bin/
COPY --from=ruby /usr/local/lib/ruby /usr/local/lib/ruby
COPY --from=ruby /usr/local/lib/libruby.so* /usr/local/lib/
RUN ldconfig && ruby --version && gem --version && bundle --version

# Docker CLI and the buildx plugin (the daemon is the host's).
COPY --from=dockercli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=dockercli /usr/local/libexec/docker/cli-plugins/docker-buildx /usr/local/libexec/docker/cli-plugins/docker-buildx

# uv, poetry, hf and ansible-galaxy. ansible-core needs Python 3.13, newer than
# Debian's: uv installs one for it.
COPY --from=uv /uv /uvx /usr/local/bin/
ENV UV_TOOL_DIR=/opt/uv-tools UV_TOOL_BIN_DIR=/usr/local/bin UV_PYTHON_INSTALL_DIR=/opt/uv-python
RUN uv tool install "poetry==${POETRY_VERSION}" \
 && uv tool install "huggingface_hub==${HUGGINGFACE_HUB_VERSION}" \
 && uv tool install --python 3.13 "ansible-core==${ANSIBLE_CORE_VERSION}"

# Downloads below give up on a stalled transfer (under 1 KiB/s for a minute)
# and retry, instead of hanging the build forever on a dropped connection.
RUN printf 'retry = 5\nretry-all-errors\nconnect-timeout = 20\nspeed-limit = 1024\nspeed-time = 60\n' > /root/.curlrc

# Gradle.
RUN curl -fsSL -o /tmp/gradle.zip "https://services.gradle.org/distributions/gradle-${GRADLE_VERSION}-bin.zip" \
 && unzip -q /tmp/gradle.zip -d /opt \
 && ln -s "/opt/gradle-${GRADLE_VERSION}/bin/gradle" /usr/local/bin/gradle \
 && rm /tmp/gradle.zip

# .NET SDK (the NuGet test targets net10.0).
ENV DOTNET_ROOT=/usr/share/dotnet DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1
RUN curl -fsSL -o /tmp/dotnet-install.sh https://dot.net/v1/dotnet-install.sh \
 && bash /tmp/dotnet-install.sh --channel "${DOTNET_CHANNEL}" --install-dir "${DOTNET_ROOT}" \
 && ln -s "${DOTNET_ROOT}/dotnet" /usr/local/bin/dotnet \
 && rm /tmp/dotnet-install.sh

# Rust (cargo).
ENV RUSTUP_HOME=/usr/local/rustup CARGO_HOME=/usr/local/cargo PATH=/usr/local/cargo/bin:$PATH
RUN curl -fsSL https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain stable --no-modify-path

# Helm, crane and cosign.
RUN curl -fsSL "https://get.helm.sh/helm-${HELM_VERSION}-linux-${TARGETARCH}.tar.gz" | tar -xz -C /tmp \
 && mv "/tmp/linux-${TARGETARCH}/helm" /usr/local/bin/helm \
 && rm -r "/tmp/linux-${TARGETARCH}" \
 && curl -fsSL -o /usr/local/bin/cosign "https://github.com/sigstore/cosign/releases/download/${COSIGN_VERSION}/cosign-linux-${TARGETARCH}" \
 && chmod +x /usr/local/bin/cosign \
 && GOBIN=/usr/local/bin go install "github.com/google/go-containerregistry/cmd/crane@${CRANE_VERSION}" \
 && go clean -cache -modcache

# Terraform and OpenTofu, checked against their release SHA256SUMS.
RUN set -e; cd /tmp \
 && curl -fsSLO "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_${TARGETARCH}.zip" \
 && curl -fsSL "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_SHA256SUMS" | grep "_linux_${TARGETARCH}.zip$" | sha256sum -c - \
 && curl -fsSLO "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_linux_${TARGETARCH}.zip" \
 && curl -fsSL "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_SHA256SUMS" | grep "_linux_${TARGETARCH}.zip$" | sha256sum -c - \
 && unzip -o -q "terraform_${TERRAFORM_VERSION}_linux_${TARGETARCH}.zip" terraform -d /usr/local/bin \
 && unzip -o -q "tofu_${TOFU_VERSION}_linux_${TARGETARCH}.zip" tofu -d /usr/local/bin \
 && rm -f ./*.zip

# Composer, checked against its published sha256.
RUN curl -fsSLo /usr/local/bin/composer "https://getcomposer.org/download/${COMPOSER_VERSION}/composer.phar" \
 && curl -fsSL "https://getcomposer.org/download/${COMPOSER_VERSION}/composer.phar.sha256sum" | sed 's|composer.phar|/usr/local/bin/composer|' | sha256sum -c - \
 && chmod +x /usr/local/bin/composer

# Declared here, not with the other versions, so bumping them rebuilds only
# this layer.
ARG MICROMAMBA_VERSION=2.10.0-0
ARG PIXI_VERSION=v0.86.0
ARG RATTLER_BUILD_VERSION=v0.81.0
# The conda clients, static binaries checked against their published
# sha256: micromamba (conda and mamba's solver), pixi and rattler-build
# (its upload artifactory command PUTs to {channel}/{subdir}/{file}).
RUN set -e; \
    case "${TARGETARCH}" in amd64) sd=linux-64; tr=x86_64 ;; arm64) sd=linux-aarch64; tr=aarch64 ;; *) echo "unsupported ${TARGETARCH}" >&2; exit 1 ;; esac; \
    get() { curl -fsSLo "$2" "$1" && echo "$(curl -fsSL "$1.sha256" | cut -d' ' -f1)  $2" | sha256sum -c - && chmod +x "$2"; }; \
    get "https://github.com/mamba-org/micromamba-releases/releases/download/${MICROMAMBA_VERSION}/micromamba-${sd}" /usr/local/bin/micromamba; \
    get "https://github.com/prefix-dev/pixi/releases/download/${PIXI_VERSION}/pixi-${tr}-unknown-linux-musl.tar.gz" /tmp/pixi.tar.gz; \
    tar -xzf /tmp/pixi.tar.gz -C /usr/local/bin pixi && rm /tmp/pixi.tar.gz; \
    get "https://github.com/prefix-dev/rattler-build/releases/download/${RATTLER_BUILD_VERSION}/rattler-build-${tr}-unknown-linux-musl" /usr/local/bin/rattler-build; \
    micromamba --version; pixi --version; rattler-build --version

# R (R CMD build, Rscript with install.packages), Debian's build: its own
# layer, so a change here does not rebuild the clients above.
RUN apt-get update \
 && apt-get install -y --no-install-recommends r-base-core \
 && rm -rf /var/lib/apt/lists/* \
 && R --version | head -1

# MLflow (tracking server and client) for the artifact store tests.
ARG MLFLOW_VERSION=3.18.1
# Its own uv tool environment: the tests run that environment's python, found
# next to the mlflow command.
RUN uv tool install "mlflow==${MLFLOW_VERSION}" \
 && mlflow --version

# Every client must answer; a broken install fails the build, not the tests.
RUN set -e; for c in docker npm pnpm yarn python3 uv poetry hf php composer ruby gem bundle ansible-galaxy mvn gradle go helm dotnet cargo crane cosign terraform tofu micromamba pixi rattler-build R Rscript mlflow curl wget; do \
      command -v "$c" >/dev/null || { echo "missing $c" >&2; exit 1; }; \
    done; docker buildx version; helm version; dotnet --version; cargo --version; ansible-galaxy --version

WORKDIR /src
