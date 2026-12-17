import type { Format, RepositoryType } from '../api/types';

export interface CodeLine {
  text: string;
  comment?: boolean;
}

/**
 * One repository a client should be pointed at. Everything comes from the
 * server (`repository.url` or `/me/client-endpoints`); no host is hard-coded.
 */
export interface ClientTarget {
  format: Format;
  repository: string;
  /** The repository URL clients use: `https://host/repository/<repo>/`, or `host/<repo>` for docker. */
  url?: string;
  /** Docker only: the registry host to log in to when no image URL is known. */
  host?: string;
  type?: RepositoryType;
  /** Hosted repositories, and groups with a write member, also accept uploads. */
  publishes?: boolean;
  /** Reading needs no credentials (the repository allows anonymous read). */
  anonymousRead?: boolean;
  /** Who is signed in; a placeholder is shown when unknown. */
  username?: string;
  /** A real token to put in the snippets (shown once after creating one); a placeholder otherwise. */
  token?: string;
  /** Docker only: the registry is a plain-HTTP connector port (clients need their insecure flag). */
  plainRegistry?: boolean;
}

export interface ClientSetup {
  /** Shell commands to run first (e.g. exporting the token), kept out of a config file block. */
  shell?: CodeLine[];
  /** Read access: configure the client with the repository and a token. */
  setup: CodeLine[];
  /** Upload commands; empty when the repository does not accept uploads. */
  publish: CodeLine[];
}

const TOKEN = '<token>';
const slash = (u: string) => (u.endsWith('/') ? u : `${u}/`);
const noScheme = (u: string) => u.replace(/^https?:/, '');
/** The registry host docker clients log in to: the image URL up to the first slash. */
const dockerHost = (url: string) => url.replace(/^https?:\/\//, '').split('/')[0] ?? url;
/** `https://host/path` with `user:token@` inserted after the scheme. */
const withCredentials = (url: string, user: string, token = TOKEN) => url.replace(/^(https?:\/\/)/, `$1${user}:${token}@`);
const c = (text: string): CodeLine => ({ text, comment: true });
const l = (text: string): CodeLine => ({ text });
/** Clients that refuse plain http to other hosts accept it for these. */
const LOOPBACK = /^(localhost|127\.\d+\.\d+\.\d+|\[::1\])(:\d+)?$/;
const plainHttp = (url: string) => url.startsWith('http://');
/** Whether `url` is plain http to a host that is not this machine. */
const remoteHttp = (url: string) => plainHttp(url) && !LOOPBACK.test(dockerHost(url));
/** The registry name cargo knows a repository by: `crates-io` is cargo's own source name. */
const cargoRegistry = (repo: string) => (repo === 'crates-io' ? 'hangar-crates-io' : repo);
/**
 * The server id ansible-galaxy knows a repository by. ansible-core reads
 * `ANSIBLE_GALAXY_SERVER_<ID>_URL` with the id upper-cased as written, so the
 * id keeps to letters, digits and underscores.
 */
const galaxyServer = (repo: string) => repo.replace(/[^A-Za-z0-9_]/g, '_');
/** A repository that stands in for a public one: proxies and groups (not hosted, nor unknown). */
const mirrors = (t: ClientTarget) => t.type === 'proxy' || t.type === 'group';

/**
 * Copyable client configuration for one repository, matching the format
 * guides in docs/guides. Credentials are placeholders: a personal access token
 * goes where `<token>` is.
 */
export function clientSetup(t: ClientTarget): ClientSetup {
  const user = t.username || '<username>';
  const tok = t.token || TOKEN;
  const repo = t.repository;
  const url = t.url ? slash(t.url) : '';
  switch (t.format) {
    case 'nuget': {
      const index = `${url}index.json`;
      // .NET 9 and later refuse http sources unless the source allows it.
      const insecure = plainHttp(url) ? ' --allow-insecure-connections' : '';
      return {
        setup: [
          c('# The service index is public; restoring packages needs the token'),
          l(`dotnet nuget add source ${index} -n ${repo} -u ${user} -p ${tok} --store-password-in-clear-text${insecure}`),
        ],
        publish: t.publishes ? [l(`dotnet nuget push <package>.nupkg -s ${index} -k ${tok}`)] : [],
      };
    }
    case 'npm':
      return {
        setup: [c('# .npmrc in the project or your home directory'), l(`registry=${url}`), l(`${noScheme(url)}:_authToken=${tok}`)],
        publish: t.publishes ? [l(`npm publish --registry ${url}`)] : [],
      };
    case 'pypi':
      return {
        setup: [
          l(`pip config set global.index-url ${withCredentials(`${url}simple/`, '__token__', tok)}`),
          // pip ignores plain-http indexes on other hosts unless they are trusted.
          ...(remoteHttp(url) ? [l(`pip config set global.trusted-host ${dockerHost(url).replace(/:\d+$/, '')}`)] : []),
        ],
        publish: t.publishes ? [l(`twine upload --repository-url ${url} -u __token__ -p ${tok} dist/*`)] : [],
      };
    case 'maven': {
      const server = `    <server><id>${repo}</id><username>${user}</username><password>\${env.HANGAR_TOKEN}</password></server>`;
      // A proxy or group stands in for Maven Central: mirror everything to it. A hosted
      // repository holds only your own artifacts, so it is added next to Central instead.
      const read = mirrors(t)
        ? [l('  <mirrors>'), l(`    <mirror><id>${repo}</id><mirrorOf>*</mirrorOf><url>${url}</url></mirror>`), l('  </mirrors>')]
        : [
            l('  <profiles>'),
            l(`    <profile><id>${repo}</id>`),
            l(`      <repositories><repository><id>${repo}</id><url>${url}</url></repository></repositories>`),
            l('    </profile>'),
            l('  </profiles>'),
            l(`  <activeProfiles><activeProfile>${repo}</activeProfile></activeProfiles>`),
          ];
      return {
        shell: [l(`export HANGAR_TOKEN=${tok}`)],
        setup: [c('<!-- ~/.m2/settings.xml -->'), l('<settings>'), l('  <servers>'), l(server), l('  </servers>'), ...read, l('</settings>')],
        publish: t.publishes
          ? [
              c('<!-- pom.xml; the <server> above holds the credentials -->'),
              l('<distributionManagement>'),
              l(`  <repository><id>${repo}</id><url>${url}</url></repository>`),
              l('</distributionManagement>'),
              l('mvn deploy'),
            ]
          : [],
      };
    }
    case 'docker': {
      const image = t.url?.replace(/\/+$/, '');
      const host = t.host ?? (image ? dockerHost(image) : '');
      return {
        setup: [
          ...(t.url && remoteHttp(t.url)
            ? [c(`# Plain http: add "${host}" to "insecure-registries" in the Docker daemon settings first`)]
            : []),
          l(`echo '${tok}' | docker login ${host} -u ${user} --password-stdin`),
          ...(image ? [l(`docker pull ${image}/<image>:<tag>`)] : []),
        ],
        publish:
          t.publishes && image ? [l(`docker tag <image>:<tag> ${image}/<image>:<tag>`), l(`docker push ${image}/<image>:<tag>`)] : [],
      };
    }
    case 'mlflow': {
      // An MLflow artifact root: the tracking server hands it out, clients
      // write and read it with the credentials they send to the server.
      const root = `${slash(url)}api/2.0/mlflow-artifacts/artifacts`;
      return {
        shell: [l(`export MLFLOW_TRACKING_USERNAME=${user}`), l(`export MLFLOW_TRACKING_PASSWORD=${tok}`)],
        setup: [
          c('# the tracking server: runs and the registry in its database, artifacts in Hangar'),
          l(`mlflow server --backend-store-uri <database-uri> --default-artifact-root ${root} --no-serve-artifacts`),
          c('# or for one experiment'),
          l(`mlflow.create_experiment("<name>", artifact_location="${root}/<name>")`),
        ],
        publish: [],
      };
    }
    case 'raw':
      return {
        setup: [l(`curl -u ${user}:${tok} -fLO ${url}<path>`)],
        publish: t.publishes ? [l(`curl -u ${user}:${tok} --upload-file ./<file> ${url}<path>/<file>`)] : [],
      };
    case 'helm':
      return {
        setup: [l(`helm repo add ${repo} ${url} --username ${user} --password ${tok}`), l('helm repo update')],
        publish: t.publishes
          ? [
              l(`helm cm-push ./<chart>-<version>.tgz ${repo}`),
              c('# or without the plugin'),
              l(`curl -u ${user}:${tok} --upload-file ./<chart>-<version>.tgz ${url}<chart>-<version>.tgz`),
            ]
          : [],
      };
    case 'go': {
      const proxy = url.replace(/\/+$/, '');
      const publish = t.publishes
        ? [c('# A module zip built with golang.org/x/mod/zip (see the Go guide)'), l(`curl -u token:${tok} --upload-file <version>.zip ${url}<module>/@v/<version>.zip`)]
        : [];
      const goproxy = l(`go env -w GOPROXY=${proxy},direct`);
      const private_ = [
        c('# Private modules: fetch them through Hangar, never ask sum.golang.org'),
        l('go env -w GOPRIVATE=<module prefix> GONOPROXY=none GONOSUMDB=<module prefix>'),
      ];
      if (plainHttp(url)) {
        // The go command never sends .netrc credentials over plain http.
        return {
          setup: t.anonymousRead
            ? [c('# Anonymous read is on: no credentials needed'), goproxy, ...private_]
            : [
                c('# The go command sends credentials over HTTPS only, and this server is plain http.'),
                c(`# Serve Hangar over HTTPS, or turn on anonymous read for ${repo}; then:`),
                goproxy,
                ...private_,
              ],
          publish,
        };
      }
      return {
        // The go command matches the netrc machine against host[:port] of the URL.
        setup: [goproxy, ...private_, c('# ~/.netrc'), l(`machine ${dockerHost(url)} login token password ${tok}`)],
        publish,
      };
    }
    case 'cargo': {
      // Proxies and groups stand in for crates.io; a hosted repository is named per dependency.
      const replace = mirrors(t);
      const reg = cargoRegistry(repo);
      const env = `CARGO_REGISTRIES_${reg.toUpperCase().replace(/-/g, '_')}_TOKEN`;
      return {
        setup: [
          c('# ~/.cargo/config.toml'),
          l('[registry]'),
          l('global-credential-providers = ["cargo:token"]'),
          l(`[registries.${reg}]`),
          l(`index = "sparse+${url}index/"`),
          ...(replace ? [l('[source.crates-io]'), l(`replace-with = "${reg}"`)] : []),
          c(`# Then store the token (or export ${env}=${tok})`),
          l(`echo '${tok}' | cargo login --registry ${reg}`),
        ],
        publish: t.publishes ? [l(`cargo publish --registry ${reg}`)] : [],
      };
    }
    case 'ansible': {
      // Proxies and groups stand in for Galaxy; a hosted repository holds only your own
      // collections, so Galaxy stays on the list after it.
      const id = galaxyServer(repo);
      const env = `ANSIBLE_GALAXY_SERVER_${id.toUpperCase()}`;
      return {
        setup: [
          c('# ansible.cfg in the project (or ~/.ansible.cfg)'),
          l('[galaxy]'),
          l(`server_list = ${mirrors(t) ? id : `${id}, release_galaxy`}`),
          l(`[galaxy_server.${id}]`),
          l(`url = ${url}`),
          l(`token = ${tok}`),
          ...(mirrors(t) ? [] : [l('[galaxy_server.release_galaxy]'), l('url = https://galaxy.ansible.com/')]),
          c(`# Or in the environment: ANSIBLE_GALAXY_SERVER_LIST=${id}, ${env}_URL, ${env}_TOKEN`),
        ],
        publish: t.publishes
          ? [l('ansible-galaxy collection build'), l(`ansible-galaxy collection publish ./<namespace>-<name>-<version>.tar.gz --server ${id}`)]
          : [],
      };
    }
    case 'rubygems': {
      // Bundler and gem read HTTP Basic credentials; gem push sends GEM_HOST_API_KEY.
      const src = url.endsWith('/') ? url : `${url}/`;
      return {
        shell: [l(`bundle config set --global ${src} ${user}:${tok}`)],
        setup: [c('# Gemfile'), l(`source "${src}"`), c('# or for gem install: gem sources --add https://<user>:<token>@' + src.replace(/^https?:\/\//, ''))],
        publish: t.publishes
          ? [l(`export GEM_HOST_API_KEY=${tok}`), l(`gem push --host ${src.replace(/\/$/, '')} <name>-<version>.gem`)]
          : [],
      };
    }
    case 'conda': {
      // A conda channel: conda and mamba take Basic credentials in the
      // channel URL (masked in their output), pixi stores them per host.
      const src = slash(url);
      const channel = t.anonymousRead ? src : withCredentials(src, user, tok);
      return {
        setup: [
          c('# conda / mamba'),
          l(`conda config --add channels ${channel}`),
          c('# pixi: add the URL to channels in pixi.toml, then store the credentials once (by host name, no port)'),
          l(`pixi auth login ${dockerHost(src).replace(/:\d+$/, '')} --username ${user} --password ${tok}`),
        ],
        publish: t.publishes
          ? [
              l(`curl -u ${user}:${tok} -T <name>-<version>-<build>.conda ${src}<subdir>/`),
              c('# or with rattler-build: it uploads to <url><channel>/<subdir>/<file> (the URL ends with a slash)'),
              l(`rattler-build upload artifactory --url ${src.replace(/[^/]+\/$/, '')} --channel ${t.repository} --username ${user} --password ${tok} <package>.conda`),
            ]
          : [],
      };
    }
    case 'cran': {
      // A CRAN-style R repository: R takes Basic credentials in the repos URL
      // (pak and renv read the same option); packages are uploaded with curl.
      const src = slash(url);
      const repo = (t.anonymousRead ? src : withCredentials(src, user, tok)).replace(/\/$/, '');
      return {
        setup: [
          c('# ~/.Rprofile (or the project .Rprofile): install.packages, pak and renv read it'),
          l(`options(repos = c(hangar = "${repo}"))`),
        ],
        publish: t.publishes
          ? [
              c('# R CMD build writes <name>_<version>.tar.gz; binaries go to bin/windows/contrib/<R x.y>/ and bin/macosx/<flavour>/contrib/<R x.y>/'),
              l(`curl -u ${user}:${tok} -T <name>_<version>.tar.gz ${src}src/contrib/`),
            ]
          : [],
      };
    }
    case 'mcp': {
      // An MCP registry: clients read v0.1/servers under the repository URL;
      // mcp-publisher publishes with a token file naming the registry.
      const base = url.replace(/\/$/, '');
      return {
        setup: [
          c('# the registry URL for MCP clients (GitHub Copilot and VS Code: the MCP registry setting)'),
          l(base),
          c('# list the servers'),
          l(`curl -H "Authorization: Bearer ${tok}" "${base}/v0.1/servers?version=latest"`),
        ],
        publish: t.publishes
          ? [
              c('# mcp-publisher sends its token file\'s token to the registry it names'),
              l(`mkdir -p ~/.config/mcp-publisher && printf '{"token":"%s","method":"none","registry":"%s"}' "${tok}" "${base}" > ~/.config/mcp-publisher/token.json`),
              l('mcp-publisher publish'),
            ]
          : [],
      };
    }
    case 'composer': {
      // A "composer" repository in composer.json; credentials in auth.json (http-basic).
      const host = dockerHost(url);
      const repoURL = url.replace(/\/$/, '');
      return {
        shell: [l(`composer config --global --auth http-basic.${host} ${user} ${tok}`)],
        setup: [
          c('# composer.json'),
          l('"repositories": ['),
          l(`    { "type": "composer", "url": "${repoURL}" }${mirrors(t) ? ',' : ''}`),
          ...(mirrors(t) ? [l('    { "packagist.org": false }')] : []),
          l('],'),
          ...(plainHttp(url) ? [l('"config": { "secure-http": false },')] : []),
        ],
        publish: t.publishes
          ? [
              c('# a zip of the package with composer.json at its root (git archive does it)'),
              l(`git archive --format=zip -o package.zip HEAD`),
              l(`curl -fu ${user}:${tok} --upload-file package.zip ${repoURL}/packages/upload/<vendor>/<package>/<version>`),
            ]
          : [],
      };
    }
    case 'huggingface': {
      // huggingface_hub, transformers, datasets and the hf CLI read HF_ENDPOINT and HF_TOKEN.
      return {
        shell: [],
        setup: [l(`export HF_ENDPOINT=${url.replace(/\/$/, '')}`), l(`export HF_TOKEN="${tok}"`)],
        // Uploads go through Xet (hf_xet) or LFS: Hangar takes both.
        publish: t.publishes ? [l('hf upload <org>/<model> ./model-dir . --commit-message "Upload"'), c('# datasets: add --repo-type dataset')] : [],
      };
    }
    case 'terraform': {
      // Providers come through the network mirror (HTTPS only); modules through the
      // registry at the host root, addressed <host>/<repo>__<namespace>/<name>/<system>.
      const host = dockerHost(url);
      return {
        setup: [
          c('# ~/.terraformrc (Terraform) or ~/.tofurc (OpenTofu)'),
          l(`credentials "${host}" {`),
          l(`  token = "${tok}"`),
          l('}'),
          ...(mirrors(t) || t.type === 'hosted'
            ? [l('provider_installation {'), l('  network_mirror {'), l(`    url = "${url}providers/"`), l('  }'), l('}')]
            : []),
          c(`# Modules: source = "${host}/${repo ?? "<repository>"}__<namespace>/<name>/<system>"`),
        ],
        publish: t.publishes
          ? [
              l(`curl -fT terraform-provider-<type>_<version>_<os>_<arch>.zip -H "Authorization: Bearer ${tok}" \\`),
              l(`  ${url}providers/<hostname>/<namespace>/<type>/<version>/`),
              l(`tar -czf module.tar.gz -C ./module . && curl -fT module.tar.gz -H "Authorization: Bearer ${tok}" \\`),
              l(`  ${url}v1/modules/<namespace>/<name>/<system>/<version>`),
            ]
          : [],
      };
    }
    case 'apk': {
      // apk reads /etc/apk/repositories (credentials in the URL); a proxy passes
      // Alpine's signed indexes through, a hosted repository signs with its own
      // RSA key, installed under the name its signatures use.
      const proxy = t.type === 'proxy';
      const base = (t.anonymousRead ? url : withCredentials(url, user, tok)).replace(/\/$/, '');
      const key = `hangar-${dockerHost(url).replace(/:\d+$/, '')}-${repo}.rsa.pub`;
      return {
        setup: [
          ...(proxy
            ? [c('# Signed by Alpine: the image already has its keys')]
            : [l(`wget -O /etc/apk/keys/${key} ${base}/keys/${key}`)]),
          l(`echo "${base}/v3.25/main" >> /etc/apk/repositories`),
          ...(proxy ? [l(`echo "${base}/v3.25/community" >> /etc/apk/repositories`)] : []),
          l('apk update'),
        ],
        publish: t.publishes ? [l(`curl -u ${user}:${tok} -T <name>-<version>-r<n>.apk ${url}v3.25/main/<arch>/`)] : [],
      };
    }
    case 'apt': {
      // A proxy passes the remote's signed metadata through: trust the remote's archive key.
      const proxy = t.type === 'proxy';
      const keyring = proxy ? '/usr/share/keyrings/debian-archive-keyring.gpg' : `/etc/apt/keyrings/${repo}.gpg`;
      // apt sends auth.conf credentials over plain http only when the entry names the scheme.
      const machine = url.startsWith('http://') ? `http://${dockerHost(url)}` : dockerHost(url);
      return {
        setup: [
          ...(proxy
            ? [c("# Signed by the remote archive: use its keyring (Ubuntu: ubuntu-archive-keyring.gpg)")]
            : [l(`curl -fsSL -u ${user}:${tok} ${url}public.gpg | sudo tee ${keyring} > /dev/null`)]),
          l(`sudo tee /etc/apt/sources.list.d/${repo}.sources <<'EOF'`),
          l('Types: deb'),
          l(`URIs: ${url}`),
          l(`Suites: ${proxy ? 'bookworm' : 'stable'}`),
          l('Components: main'),
          l(`Signed-By: ${keyring}`),
          l('EOF'),
          c('# Private repositories: credentials for apt (mode 0600)'),
          l(`echo 'machine ${machine} login ${user} password ${tok}' | sudo tee /etc/apt/auth.conf.d/${repo}.conf > /dev/null`),
          l(`sudo chmod 600 /etc/apt/auth.conf.d/${repo}.conf && sudo apt-get update`),
        ],
        publish: t.publishes
          ? [l(`curl -u ${user}:${tok} --upload-file ./<package>.deb "${url}upload?distribution=stable&component=main"`)]
          : [],
      };
    }
    case 'rpm': {
      // A proxy serves the remote's metadata and packages, signed (if at all) by the remote.
      const proxy = t.type === 'proxy';
      return {
        setup: [
          l(`sudo tee /etc/yum.repos.d/${repo}.repo <<'EOF'`),
          l(`[${repo}]`),
          l(`name=${repo}`),
          l(`baseurl=${url}`),
          l('enabled=1'),
          ...(proxy
            ? [l('gpgcheck=1'), l('repo_gpgcheck=0'), l('gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-Rocky-9')]
            : [
                c('# repomd.xml is signed by Hangar; set gpgcheck=1 when your packages are signed'),
                l('gpgcheck=0'),
                l('repo_gpgcheck=1'),
                l(`gpgkey=${url}public.key`),
              ]),
          l(`username=${user}`),
          l(`password=${tok}`),
          l('EOF'),
          l(`sudo dnf makecache --repo ${repo}`),
        ],
        publish: t.publishes ? [l(`curl -u ${user}:${tok} --upload-file ./<package>.rpm ${url}<package>.rpm`)] : [],
      };
    }
  }
}

/** Set-up and publish lines in one block, the publish part under its own heading. */
export function clientLines(t: ClientTarget): CodeLine[] {
  const { shell = [], setup, publish } = clientSetup(t);
  // One block: shell commands become comments so the config part stays copyable.
  const head = shell.map((x) => c(`# ${x.text}`));
  return publish.length ? [...head, ...setup, c('# Publish'), ...publish] : [...head, ...setup];
}

/** One package version to install. */
/** A Scala artifact's cross-version suffix: etl_2.13 is etl built for Scala 2.13. */
const SCALA_SUFFIX = /_(2\.1[0-3]|3)$/;

/**
 * sbt, Coursier and Spark commands for a Maven artifact. A Scala artifact
 * (name_2.13) is written with %% in sbt, which adds the suffix for the
 * project's Scala version. sbt sends credentials for the realm "Hangar".
 */
function scalaCommands(url: string, user: string, group: string, name: string, v: string): InstallCommand[] {
  const host = dockerHost(url).replace(/:\d+$/, '');
  const scala = SCALA_SUFFIX.exec(name);
  const dep = scala ? `"${group}" %% "${name.slice(0, scala.index)}" % "${v}"` : `"${group}" % "${name}" % "${v}"`;
  const coords = `${group}:${name}:${v}`;
  return [
    {
      id: 'sbt',
      label: 'sbt',
      lines: [
        c('// build.sbt; HANGAR_TOKEN holds your token'),
        plainHttp(url) ? l(`resolvers += ("hangar" at "${url}").withAllowInsecureProtocol(true)`) : l(`resolvers += "hangar" at "${url}"`),
        l(`credentials += Credentials("Hangar", "${host}", "${user}", sys.env("HANGAR_TOKEN"))`),
        l(`libraryDependencies += ${dep}`),
      ],
    },
    {
      id: 'coursier',
      label: 'Coursier',
      lines: [
        c('# COURSIER_CREDENTIALS takes host user:password'),
        l(`export COURSIER_CREDENTIALS="${host} ${user}:$HANGAR_TOKEN"`),
        l(`cs fetch ${coords} -r ${url}`),
      ],
    },
    {
      id: 'mill',
      label: 'Mill',
      lines: [
        c('// build.mill (Mill 1.x); Coursier reads COURSIER_CREDENTIALS="host user:token"'),
        l(`def repositories = Seq("${url}")`),
        l(`def mvnDeps = Seq(mvn"${scala ? `${group}::${name.slice(0, scala.index)}` : `${group}:${name}`}:${v}")`),
      ],
    },
    {
      id: 'spark',
      label: 'Spark',
      lines: [
        c('# spark-submit resolves --packages through Ivy from this repository'),
        l(`spark-submit --repositories ${withCredentials(url, user, '$HANGAR_TOKEN')} --packages ${coords} job.jar`),
      ],
    },
  ];
}

export interface PackageVersion {
  /** Scope, groupId or image path prefix; empty when the format has none. */
  namespace?: string;
  name: string;
  version: string;
  /** Docker only: the version is an AI model of this layout (ollama, docker, modelpack). */
  model?: string;
  /** Hugging Face only: "dataset" for a dataset (else a model). */
  kind?: string;
  /** Hugging Face only: the model is GGUF files (llama.cpp). */
  gguf?: boolean;
}

/**
 * hfToken spells a Hangar token as llama.cpp sends it: llama.cpp passes on
 * only tokens shaped like Hugging Face's ("hf_" and letters and digits), and
 * Hangar reads "hf_hgr" + the token's body as the token.
 */
export function hfToken(tok: string): string {
  return tok.startsWith('hgr_') ? `hf_hgr${tok.slice(4)}` : 'hf_hgr<token without hgr_>';
}

/** Install commands for one exact version with one client. */
export interface InstallCommand {
  id: string;
  label: string;
  lines: CodeLine[];
}

/**
 * Commands that install `p` from the repository `t`, one per common client
 * of the format (npm, pnpm and Yarn; dotnet and PackageReference; Maven and
 * Gradle; pip and uv; docker and Podman; curl). Empty without a repository URL.
 */
export function installCommands(
  t: Pick<ClientTarget, 'format' | 'url' | 'username' | 'token' | 'plainRegistry'> & { repository?: string },
  p: PackageVersion,
): InstallCommand[] {
  if (!t.url) return [];
  const user = t.username || '<username>';
  const tok = t.token || TOKEN;
  const url = slash(t.url);
  const v = p.version;
  const full = p.namespace ? `${p.namespace}/${p.name}` : p.name;
  switch (t.format) {
    case 'npm':
      return [
        { id: 'npm', label: 'npm', lines: [l(`npm install ${full}@${v} --registry ${url}`)] },
        { id: 'pnpm', label: 'pnpm', lines: [l(`pnpm add ${full}@${v} --registry ${url}`)] },
        { id: 'yarn', label: 'Yarn', lines: [l(`yarn config set npmRegistryServer ${url}`), l(`yarn add ${full}@${v}`)] },
      ];
    case 'nuget':
      return [
        { id: 'dotnet', label: 'dotnet CLI', lines: [l(`dotnet add package ${p.name} --version ${v} --source ${url}index.json`)] },
        { id: 'csproj', label: 'PackageReference', lines: [c('<!-- in the project file -->'), l(`<PackageReference Include="${p.name}" Version="${v}" />`)] },
      ];
    case 'maven':
      return [
        {
          id: 'maven',
          label: 'Maven',
          lines: [
            c('<!-- pom.xml -->'),
            l('<dependency>'),
            l(`  <groupId>${p.namespace ?? ''}</groupId>`),
            l(`  <artifactId>${p.name}</artifactId>`),
            l(`  <version>${v}</version>`),
            l('</dependency>'),
          ],
        },
        {
          id: 'gradle',
          label: 'Gradle',
          lines: [
            c('// build.gradle.kts; HANGAR_TOKEN holds your token'),
            l('repositories {'),
            l('    maven {'),
            l(`        url = uri("${url}")`),
            ...(plainHttp(url) ? [l('        isAllowInsecureProtocol = true')] : []),
            l(`        credentials { username = "${user}"; password = System.getenv("HANGAR_TOKEN") }`),
            l('    }'),
            l('}'),
            l('dependencies {'),
            l(`    implementation("${p.namespace ?? ''}:${p.name}:${v}")`),
            l('}'),
          ],
        },
        ...scalaCommands(url, user, p.namespace ?? '', p.name, v),
      ];
    case 'pypi': {
      // --index-url replaces the configured index, credentials included: carry the token.
      const index = withCredentials(`${url}simple/`, '__token__', tok);
      const trusted = remoteHttp(url) ? ` --trusted-host ${dockerHost(url).replace(/:\d+$/, '')}` : '';
      return [
        { id: 'pip', label: 'pip', lines: [l(`pip install ${p.name}==${v} --index-url ${index}${trusted}`)] },
        { id: 'uv', label: 'uv', lines: [l(`uv pip install ${p.name}==${v} --index-url ${index}`)] },
      ];
    }
    case 'docker': {
      const registry = t.url.replace(/\/+$/, '');
      const image = `${registry}/${full}:${v}`;
      const oras = { id: 'oras', label: 'ORAS', lines: [l(`oras pull ${t.plainRegistry ? '--plain-http ' : ''}${image}`)] };
      switch (p.model) {
        case 'ollama': {
          // Ollama names are host/namespace/model: the repository needs its own host or port.
          const ownHost = !t.repository || !registry.endsWith(`/${t.repository}`);
          const lines = ownHost
            ? [l(`ollama pull ${t.plainRegistry ? '--insecure ' : ''}${image}`)]
            : [c('# Ollama needs this repository on its own host or port: give it a connector'), l(`ollama pull ${image}`)];
          return [{ id: 'ollama', label: 'Ollama', lines }, oras];
        }
        case 'docker':
          return [{ id: 'docker-model', label: 'Docker Model Runner', lines: [l(`docker model pull ${image}`)] }, oras];
        case 'modelpack':
          return [oras];
      }
      return [
        { id: 'docker', label: 'Docker', lines: [l(`docker pull ${image}`)] },
        { id: 'podman', label: 'Podman', lines: [l(`podman pull ${image}`)] },
      ];
    }
    case 'cargo': {
      const reg = t.repository ? cargoRegistry(t.repository) : '<registry>';
      return [
        { id: 'cargo', label: 'cargo add', lines: [l(`cargo add ${p.name}@${v} --registry ${reg}`)] },
        { id: 'toml', label: 'Cargo.toml', lines: [c('# [dependencies]'), l(`${p.name} = { version = "${v}", registry = "${reg}" }`)] },
      ];
    }
    case 'ansible': {
      // Collections are named namespace.name; ansible.cfg (see the set-up snippet) points ansible-galaxy at Hangar.
      const fqcn = p.namespace ? `${p.namespace}.${p.name}` : p.name;
      return [
        { id: 'ansible-galaxy', label: 'ansible-galaxy', lines: [l(`ansible-galaxy collection install ${fqcn}:==${v}`)] },
        {
          id: 'requirements',
          label: 'requirements.yml',
          lines: [
            c('# requirements.yml; then: ansible-galaxy collection install -r requirements.yml'),
            l('collections:'),
            l(`  - name: ${fqcn}`),
            l(`    version: "==${v}"`),
          ],
        },
      ];
    }
    case 'cran':
      return [
        { id: 'r', label: 'R', lines: [l(`remotes::install_version("${p.name}", version = "${v}", repos = "${url.replace(/\/$/, '')}")`)] },
        { id: 'renv', label: 'renv', lines: [l(`renv::install("${p.name}@${v}")`)] },
      ];
    case 'conda':
      return [
        { id: 'conda', label: 'conda', lines: [l(`conda install -c ${slash(url)} ${p.name}=${v}`)] },
        { id: 'pixi', label: 'pixi', lines: [l(`pixi add ${p.name}==${v}`)] },
      ];
    case 'composer':
      return [{ id: 'composer', label: 'composer', lines: [l(`composer require ${full}:${v}`)] }];
    case 'rubygems': {
      const [ver, ...plat] = v.split('-');
      return [
        { id: 'bundler', label: 'Bundler', lines: [c('# Gemfile'), l(`gem "${p.name}", "${ver}"`)] },
        { id: 'gem', label: 'gem', lines: [l(`gem install ${p.name} -v ${ver}${plat.length ? ` --platform ${plat.join('-')}` : ''} --source ${url}`)] },
      ];
    }
    case 'huggingface': {
      const id = p.namespace ? `${p.namespace}/${p.name}` : p.name;
      const env = `HF_ENDPOINT=${url.replace(/\/$/, '')} HF_TOKEN="${tok}"`;
      const dataset = p.kind === 'dataset';
      const out: InstallCommand[] = [
        { id: 'cli', label: 'hf', lines: [l(`${env} hf download ${id}${dataset ? ' --repo-type dataset' : ''} --revision ${v}`)] },
        {
          id: 'python',
          label: 'Python',
          lines: [
            c('# with HF_ENDPOINT and HF_TOKEN set'),
            l('from huggingface_hub import snapshot_download'),
            l(`snapshot_download("${id}", ${dataset ? 'repo_type="dataset", ' : ''}revision="${v}")`),
          ],
        },
      ];
      if (dataset) {
        out.push({ id: 'datasets', label: 'datasets', lines: [c('# with HF_ENDPOINT and HF_TOKEN set'), l('from datasets import load_dataset'), l(`ds = load_dataset("${id}", revision="${v}")`)] });
        return out;
      }
      if (p.gguf) {
        // llama.cpp reads HF_ENDPOINT and resolves the default branch itself.
        const base = url.replace(/\/$/, '');
        out.push({
          id: 'llama.cpp',
          label: 'llama.cpp',
          lines: [c('# downloads the newest commit of main'), l(`HF_ENDPOINT=${base} HF_TOKEN="${hfToken(tok)}" llama-server -hf ${id}`)],
        });
        return out;
      }
      // vLLM, SGLang and transformers download through huggingface_hub, so they read HF_ENDPOINT too.
      out.push(
        { id: 'vllm', label: 'vLLM', lines: [l(`${env} vllm serve ${id} --revision ${v}`)] },
        { id: 'sglang', label: 'SGLang', lines: [l(`${env} python -m sglang.launch_server --model-path ${id} --revision ${v}`)] },
        {
          id: 'transformers',
          label: 'transformers',
          lines: [
            c('# with HF_ENDPOINT and HF_TOKEN set'),
            l('from transformers import pipeline'),
            l(`pipe = pipeline(model="${id}", revision="${v}")`),
          ],
        },
      );
      return out;
    }
    case 'mcp': {
      // A server version is a server.json; MCP clients install from its packages.
      const name = encodeURIComponent(full);
      return [{ id: 'curl', label: 'server.json', lines: [l(`curl -H "Authorization: Bearer ${tok}" ${url}v0.1/servers/${name}/versions/${encodeURIComponent(v)}`)] }];
    }
    case 'terraform': {
      // Providers are hostname/namespace + type; modules namespace + name/system.
      const ns = p.namespace ?? '';
      if (ns.includes('/')) {
        return [
          {
            id: 'required_providers',
            label: 'required_providers',
            lines: [l('terraform {'), l('  required_providers {'), l(`    ${p.name} = { source = "${ns}/${p.name}", version = "${v}" }`), l('  }'), l('}')],
          },
        ];
      }
      const host = dockerHost(t.url);
      const repo = t.repository ?? '<repository>';
      const [mod] = p.name.split('/');
      return [
        { id: 'module', label: 'module', lines: [l(`module "${mod}" {`), l(`  source  = "${host}/${repo}__${ns}/${p.name}"`), l(`  version = "${v}"`), l('}')] },
      ];
    }
    case 'apk':
      return [{ id: 'apk', label: 'apk', lines: [l(`apk add ${p.name}=${v}`)] }];
    case 'apt':
      return [{ id: 'apt', label: 'apt', lines: [l(`sudo apt-get install ${p.name}=${v}`)] }];
    case 'rpm':
      return [{ id: 'dnf', label: 'dnf', lines: [l(`sudo dnf install ${p.name}-${v}`)] }];
    case 'raw':
      return [{ id: 'curl', label: 'curl', lines: [l(`curl -u ${user}:${TOKEN} -fLO ${url}${full.replace(/^\/+/, '')}`)] }];
    case 'mlflow': {
      // A run's files are under {experiment}/{run}/, a logged model's (ids "m-...") under {experiment}/models/{model}/.
      const dir = p.namespace && p.name.startsWith('m-') ? `${p.namespace}/models/${p.name}` : full;
      return [{ id: 'mlflow', label: 'mlflow', lines: [l(`mlflow artifacts download --artifact-uri ${url}api/2.0/mlflow-artifacts/artifacts/${dir}`)] }];
    }
    case 'go': {
      // Go components are named by module path; versions carry the leading "v".
      const proxy = url.replace(/\/+$/, '');
      return [
        { id: 'go', label: 'go get', lines: [l(`GOPROXY=${proxy},direct go get ${p.name}@${v}`)] },
        { id: 'gomod', label: 'go.mod', lines: [c('// go.mod'), l(`require ${p.name} ${v}`)] },
      ];
    }
    case 'helm': {
      // `helm repo add` names the repository after the Hangar repository (see the set-up snippet).
      const repo = url.replace(/\/+$/, '').split('/').pop() ?? '<repo>';
      return [
        { id: 'helm', label: 'Helm', lines: [l(`helm install <release> ${repo}/${p.name} --version ${v}`)] },
        { id: 'pull', label: 'Pull', lines: [l(`helm pull ${repo}/${p.name} --version ${v}`)] },
      ];
    }
    default:
      return [];
  }
}
