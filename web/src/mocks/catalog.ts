/**
 * Mock packages (components, assets), search and blob store management for
 * unit tests and offline UI work. Shapes follow api/openapi.yaml; findings
 * live in findings.ts.
 */
import { http, HttpResponse, type HttpResponseResolver } from 'msw';
import type { ApiError, Asset, AssetDetail, BlobStore, BlobStoreInput, BrowseEntry, ComponentDetail, ComponentInfo, DataPreview, FacetValue, Format, PendingPromotion, PublishedComponent, Repository, ScanSummary, SearchHit } from '../api/types';
import { tokenize } from '../lib/searchQuery';
import { blobStoreList, blobStores } from './data';

const api = (path: string) => `*/api/v1${path}`;
type Guard = (request: Request, mutating?: boolean) => Response | null;

const clean: ScanSummary = { state: 'clean', critical: 0, high: 0, medium: 0, low: 0 };
const pending: ScanSummary = { state: 'pending', critical: 0, high: 0, medium: 0, low: 0 };
/** What the server reports for images: not scanned, never "clean". */
const imageNotScanned: ScanSummary = { state: 'unsupported', critical: 0, high: 0, medium: 0, low: 0, scan_error: 'image scanning not configured' };
/** Formats OSV has no ecosystem for. */
const noAdvisories = (format: string): ScanSummary => ({ state: 'unsupported', critical: 0, high: 0, medium: 0, low: 0, scan_error: `no advisory database for ${format} packages` });
const BASE_URL = 'https://pkg.acme.io';
const HOST = 'cr.acme.io';

const hex = (seed: string, len = 64) => {
  let h = 2166136261;
  let out = '';
  while (out.length < len) {
    for (const ch of seed + out.length) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0;
    out += h.toString(16).padStart(8, '0');
  }
  return out.slice(0, len);
};

interface Seed {
  id: string;
  repo: string;
  format: Format;
  ns?: string;
  name: string;
  version: string;
  daysAgo: number;
  size: number;
  downloads: number;
  scan?: ScanSummary;
  by?: PublishedComponent['publisher'];
  extra?: Partial<ComponentDetail>;
}

const ci = (n: number): PublishedComponent['publisher'] => ({ kind: 'ci', display_name: `CI · build ${n}` });

/** The libraries sbt-assembly shaded into spark-etl_2.13 (attribute embedded, group:artifact:version). */
const SPARK_ETL_EMBEDDED = [
  'com.fasterxml.jackson.core:jackson-databind:2.18.2',
  'com.github.scopt:scopt_2.13:4.1.0',
  'com.google.guava:guava:33.4.0-jre',
  'com.typesafe:config:1.4.3',
  'io.circe:circe-core_2.13:0.14.10',
  'io.circe:circe-parser_2.13:0.14.10',
  'org.apache.commons:commons-text:1.13.0',
  'org.slf4j:slf4j-api:2.0.16',
  'org.typelevel:cats-core_2.13:2.12.0',
  'org.yaml:snakeyaml:2.3',
];

/** What the upload scan found in the demo MLflow model's pickle (asset attribute modelscan). */
const MLFLOW_SCAN = {
  pickle: true,
  imports: [
    'numpy._core.multiarray._reconstruct',
    'numpy.dtype',
    'numpy.ndarray',
    'sklearn.ensemble._forest.RandomForestClassifier',
    'sklearn.tree._classes.DecisionTreeClassifier',
    'sklearn.tree._tree.Tree',
  ],
  unsafe: ['sklearn.ensemble._forest.RandomForestClassifier', 'sklearn.tree._classes.DecisionTreeClassifier', 'sklearn.tree._tree.Tree'],
  hazards: [],
};

const SEEDS: Seed[] = [
  { id: 'c_8812', repo: 'docker-prod', format: 'docker', name: 'payments-api', version: '2.14.0', daysAgo: 0, size: 186e6, downloads: 12408, by: ci(8812),
    extra: { signed: true, platforms: ['linux/amd64', 'linux/arm64'], base_image: 'distroless/java21', source_url: 'https://git.acme.io/payments/commit/7c1e9a2', downloads_30d: 12408, last_downloaded_by: 'k8s-prod' } },
  { id: 'c_8790_p', repo: 'docker-prod', format: 'docker', name: 'payments-api', version: '2.13.2', daysAgo: 7, size: 184e6, downloads: 3020, by: ci(8790) },
  { id: 'c_8701_p', repo: 'docker-prod', format: 'docker', name: 'payments-api', version: '2.13.1', daysAgo: 14, size: 183e6, downloads: 902, by: ci(8701), scan: { state: 'findings', critical: 0, high: 1, medium: 0, low: 2 } },
  { id: 'c_8790', repo: 'docker-prod', format: 'docker', name: 'auth-gateway', version: '3.2.0', daysAgo: 0, size: 92e6, downloads: 220, by: ci(8790), scan: { state: 'findings', critical: 1, high: 0, medium: 0, low: 0 } },
  { id: 'c_311', repo: 'npm-internal', format: 'npm', ns: '@acme', name: 'ui-kit', version: '5.3.1', daysAgo: 0, size: 412_000, downloads: 8100, by: ci(311), extra: { license: 'MIT', attributes: { description: 'Acme UI components', license: 'MIT' } } },
  { id: 'c_309', repo: 'npm-internal', format: 'npm', ns: '@acme', name: 'ui-kit', version: '5.3.0', daysAgo: 9, size: 409_000, downloads: 2400, by: ci(309), scan: { state: 'findings', critical: 0, high: 1, medium: 0, low: 0 } },
  { id: 'c_312', repo: 'npm-internal', format: 'npm', ns: '@acme', name: 'eslint-config', version: '3.0.1', daysAgo: 2, size: 12_000, downloads: 640, by: ci(312), scan: pending },
  // The scan states below match the findings mock: ledger-core's critical finding quarantined it.
  { id: 'c_ledger', repo: 'maven-releases', format: 'maven', ns: 'com.acme', name: 'ledger-core', version: '7.0.0', daysAgo: 3, size: 2.4e6, downloads: 9000, by: { kind: 'user', display_name: 'Jasur Karimov' },
    scan: { state: 'quarantined', critical: 1, high: 0, medium: 0, low: 0 }, extra: { quarantined: true } },
  // A Scala library: the artifact name carries the Scala version (sbt's %%).
  // An assembly (fat) JAR: the libraries shaded into it are listed and scanned too.
  { id: 'c_scala_etl', repo: 'maven-releases', format: 'maven', ns: 'com.acme.data', name: 'spark-etl_2.13', version: '1.6.0', daysAgo: 2, size: 1.1e6, downloads: 310, by: ci(6240),
    extra: { license: 'Apache-2.0', attributes: { description: 'Shared Spark transformations for the nightly jobs', license: 'Apache-2.0', embedded: SPARK_ETL_EMBEDDED } } },
  { id: 'c_scala_etl_212', repo: 'maven-releases', format: 'maven', ns: 'com.acme.data', name: 'spark-etl_2.12', version: '1.6.0', daysAgo: 2, size: 1.1e6, downloads: 140, by: ci(6240),
    extra: { license: 'Apache-2.0', attributes: { description: 'Shared Spark transformations for the nightly jobs', license: 'Apache-2.0' } } },
  { id: 'c_scala_etl_3', repo: 'maven-releases', format: 'maven', ns: 'com.acme.data', name: 'spark-etl_3', version: '1.6.0', daysAgo: 2, size: 1.0e6, downloads: 26, by: ci(6240),
    extra: { license: 'Apache-2.0', attributes: { description: 'Shared Spark transformations for the nightly jobs', license: 'Apache-2.0' } } },
  { id: 'c_log4j', repo: 'maven-central', format: 'maven', ns: 'org.apache.logging.log4j', name: 'log4j-core', version: '2.24.1', daysAgo: 30, size: 1.9e6, downloads: 84_000, by: { kind: 'service_account', display_name: 'proxy' },
    scan: { state: 'findings', critical: 0, high: 0, medium: 1, low: 0 } },
  { id: 'c_1207', repo: 'pypi-internal', format: 'pypi', name: 'acme-ml-utils', version: '0.9.4', daysAgo: 1, size: 88_000, downloads: 310, by: ci(1207), scan: { state: 'findings', critical: 0, high: 0, medium: 0, low: 1 } },
  { id: 'c_nuget', repo: 'nuget-internal', format: 'nuget', name: 'acme.core', version: '1.2.0', daysAgo: 6, size: 240_000, downloads: 75, by: ci(1501), scan: pending },
  { id: 'c_ans_tools', repo: 'platform-collections', format: 'ansible', ns: 'acme', name: 'tools', version: '1.2.0', daysAgo: 3, size: 48_000, downloads: 140, by: ci(2210),
    scan: noAdvisories('ansible'), extra: { license: 'Apache-2.0', attributes: { description: 'Roles and modules for Acme hosts', license: ['Apache-2.0'], requires_ansible: '>=2.15.0' } } },
  { id: 'c_ans_tools_p', repo: 'platform-collections', format: 'ansible', ns: 'acme', name: 'tools', version: '1.1.0', daysAgo: 21, size: 46_000, downloads: 380, by: ci(2104), scan: noAdvisories('ansible') },
  { id: 'c_ans_general', repo: 'public-galaxy', format: 'ansible', ns: 'community', name: 'general', version: '9.5.0', daysAgo: 12, size: 1.9e6, downloads: 610,
    by: { kind: 'service_account', display_name: 'proxy' }, scan: noAdvisories('ansible') },
  { id: 'c_conda', repo: 'python-conda', format: 'conda', name: 'dwh-utils', version: '1.4.0', daysAgo: 0, size: 2.1e6, downloads: 46, by: ci(3120),
    extra: { license: 'Apache-2.0', attributes: { license: ['Apache-2.0'] } } },
  { id: 'c_raw', repo: 'raw-artifacts', format: 'raw', ns: 'releases/1.4.0', name: 'app-linux-amd64.tar.gz', version: '', daysAgo: 4, size: 48e6, downloads: 52, by: ci(1400) },
  { id: 'c_ingress', repo: 'helm-charts', format: 'helm', name: 'ingress-edge', version: '1.8.0', daysAgo: 0, size: 48_000, downloads: 30, by: { kind: 'service_account', display_name: 'Argo CD' } },
  // AI models: a Hub proxy, a hosted fine-tune, an Ollama model as an OCI artifact and MLflow.
  { id: 'c_hf_qwen', repo: 'huggingface-proxy', format: 'huggingface', ns: 'Qwen', name: 'Qwen3-0.6B', version: 'c1899de', daysAgo: 2, size: 1.51e9, downloads: 1840, by: { kind: 'service_account', display_name: 'proxy' },
    scan: noAdvisories('huggingface'), extra: { license: 'apache-2.0', attributes: { kind: 'model', pipeline_tag: 'text-generation', library_name: 'transformers', weights_bytes: 1.5e9, license: 'apache-2.0' } } },
  { id: 'c_hf_intent', repo: 'models-internal', format: 'huggingface', ns: 'acme', name: 'support-intent-classifier', version: '4e7a1b2', daysAgo: 0, size: 438e6, downloads: 96, by: ci(5012),
    scan: noAdvisories('huggingface'), extra: { license: 'apache-2.0', attributes: { kind: 'model', pipeline_tag: 'text-classification', library_name: 'transformers', weights_bytes: 4.38e8, license: 'apache-2.0', description: 'Routes support tickets to the right team; fine-tuned from Qwen3-0.6B' } } },
  { id: 'c_hf_tickets', repo: 'models-internal', format: 'huggingface', ns: 'acme', name: 'support-tickets', version: '9b03d5c', daysAgo: 3, size: 24.6e6, downloads: 41, by: { kind: 'user', display_name: 'Malika Yusupova' },
    scan: noAdvisories('huggingface'), extra: { license: 'cc-by-4.0', attributes: { kind: 'dataset', license: 'cc-by-4.0', description: 'Labelled support tickets the intent classifier is trained on' } } },
  { id: 'c_ollama', repo: 'models-oci', format: 'docker', ns: 'library', name: 'qwen2.5', version: '0.5b', daysAgo: 5, size: 398e6, downloads: 410, by: { kind: 'user', display_name: 'Malika Yusupova' },
    scan: noAdvisories('docker'),
    extra: { attributes: { model: { runtime: 'ollama', format: 'gguf', name: 'qwen2.5', family: 'qwen2', architecture: 'qwen2', parameters: '494.03M', quantization: 'Q4_K_M', context_length: 32768, weights_bytes: 397_808_192, weight_files: 1 } } } },
  // Its model.pkl imports more than tensors need (see MLFLOW_SCAN): unsafe to load.
  { id: 'c_mlflow', repo: 'mlflow-artifacts', format: 'mlflow', ns: '4', name: 'm-7c1e9a20b4d84f0e', version: '', daysAgo: 1, size: 212e6, downloads: 38, by: { kind: 'user', display_name: 'Jasur Karimov' },
    scan: noAdvisories('mlflow'),
    extra: { attributes: { kind: 'model', experiment: '4', python_requirements: ['scikit-learn==1.6.1', 'pandas==2.2.3'], unsafe_files: ['4/models/m-7c1e9a20b4d84f0e/artifacts/model.pkl'] } } },
  // Packages from the other formats.
  { id: 'c_mcp', repo: 'mcp-servers', format: 'mcp', ns: 'io.github.acme', name: 'jira-mcp', version: '1.3.0', daysAgo: 6, size: 64_000, downloads: 212, by: ci(6110),
    scan: noAdvisories('mcp'), extra: { attributes: { description: 'Jira issues and sprints for coding agents' } } },
  { id: 'c_apk', repo: 'alpine-proxy', format: 'apk', name: 'curl', version: '8.11.1-r0', daysAgo: 1, size: 260_000, downloads: 5400, by: { kind: 'service_account', display_name: 'proxy' } },
  { id: 'c_cran', repo: 'cran-proxy', format: 'cran', name: 'data.table', version: '1.16.4', daysAgo: 8, size: 5.9e6, downloads: 120, by: { kind: 'service_account', display_name: 'proxy' }, extra: { license: 'MPL-2.0' } },
  { id: 'c_cargo', repo: 'crates-proxy', format: 'cargo', name: 'serde', version: '1.0.217', daysAgo: 11, size: 79_000, downloads: 860, by: { kind: 'service_account', display_name: 'proxy' }, extra: { license: 'MIT OR Apache-2.0' } },
  { id: 'c_tf_aws', repo: 'terraform-proxy', format: 'terraform', ns: 'registry.terraform.io/hashicorp', name: 'aws', version: '5.82.2', daysAgo: 4, size: 140e6, downloads: 64, by: { kind: 'service_account', display_name: 'proxy' }, scan: noAdvisories('terraform') },
  { id: 'c_go_text', repo: 'go-proxy', format: 'go', name: 'golang.org/x/text', version: 'v0.31.0', daysAgo: 5, size: 8.4e6, downloads: 730, by: { kind: 'service_account', display_name: 'proxy' }, extra: { license: 'BSD-3-Clause' } },
  { id: 'c_monolog', repo: 'packagist-proxy', format: 'composer', ns: 'monolog', name: 'monolog', version: '3.9.0', daysAgo: 12, size: 182_000, downloads: 290, by: { kind: 'service_account', display_name: 'proxy' }, extra: { license: 'MIT' } },
  { id: 'c_nokogiri', repo: 'rubygems-proxy', format: 'rubygems', name: 'nokogiri', version: '1.18.10', daysAgo: 9, size: 4.3e6, downloads: 175, by: { kind: 'service_account', display_name: 'proxy' }, extra: { license: 'MIT' } },
  { id: 'c_apt_agent', repo: 'internal-apt', format: 'apt', name: 'acme-agent', version: '1.4.0', daysAgo: 3, size: 6.8e6, downloads: 512, by: ci(6302), scan: noAdvisories('apt') },
  { id: 'c_rpm_agent', repo: 'internal-rpm', format: 'rpm', name: 'acme-agent', version: '1.4.0-1.el9', daysAgo: 3, size: 7.1e6, downloads: 388, by: ci(6302), scan: noAdvisories('rpm') },
];

const repoUrl = (format: string, repo: string) => (format === 'docker' ? `${HOST}/${repo}` : `${BASE_URL}/repository/${repo}/`);

function installCommand(s: Seed): string {
  const url = repoUrl(s.format, s.repo);
  const full = s.ns ? `${s.ns}/${s.name}` : s.name;
  switch (s.format) {
    case 'npm':
      return `npm install ${full}@${s.version} --registry ${url}`;
    case 'maven':
      return `mvn dependency:get -Dartifact=${s.ns}:${s.name}:${s.version} -DremoteRepositories=${url}`;
    case 'pypi':
      return `pip install ${s.name}==${s.version} --index-url ${url}simple/`;
    case 'docker':
      return `docker pull ${url}/${full}:${s.version}`;
    case 'nuget':
      return `dotnet add package ${s.name} --version ${s.version} --source ${url}index.json`;
    case 'ansible':
      return `ansible-galaxy collection install ${s.ns}.${s.name}:==${s.version} -s ${url}`;
    case 'conda':
      return `conda install -c ${url} ${s.name}=${s.version}`;
    case 'helm':
      return `helm pull ${s.name} --version ${s.version} --repo ${url}`;
    case 'go':
      return `GOPROXY=${url} go get ${full}@${s.version}`;
    case 'cargo':
      return `cargo add ${s.name}@${s.version} --registry ${s.repo}`;
    case 'apt':
      return `apt-get install ${s.name}=${s.version}`;
    default:
      return `curl -fLO ${url}${full}`;
  }
}

function toDetail(s: Seed, now: number): ComponentDetail {
  const sha = hex(s.id);
  return {
    id: s.id,
    format: s.format,
    namespace: s.ns ?? '',
    name: s.name,
    version: s.version,
    repository: s.repo,
    publisher: s.by ?? { kind: 'user', display_name: 'admin' },
    published_at: new Date(now - s.daysAgo * 86_400_000 - 60_000).toISOString(),
    scan: s.scan ?? (s.format === 'docker' ? imageNotScanned : clean),
    download_count: s.downloads,
    last_downloaded_at: s.downloads ? new Date(now - 120_000).toISOString() : null,
    size_bytes: s.size,
    digest: `sha256:${sha}`,
    checksums: { sha1: hex(`${s.id}1`, 40), sha256: sha },
    install_command: installCommand(s),
    signed: false,
    quarantined: false,
    ...(s.format === 'docker' ? { image: imageOf(s) } : {}),
    ...s.extra,
  };
}

/** What a docker version's manifest says: a config and three layers adding up to its size. */
function imageOf(s: Seed): ComponentDetail['image'] {
  const config = 7_400;
  const parts = [0.52, 0.38];
  const layers = parts.map((f) => Math.round((s.size - config) * f));
  layers.push(s.size - config - layers.reduce((a, b) => a + b, 0));
  return {
    media_type: 'application/vnd.oci.image.manifest.v1+json',
    size_bytes: s.size,
    config: { digest: `sha256:${hex(`${s.id}config`)}`, media_type: 'application/vnd.oci.image.config.v1+json', size_bytes: config },
    layers: layers.map((n, i) => ({ digest: `sha256:${hex(`${s.id}layer-${i + 1}`)}`, media_type: 'application/vnd.oci.image.layer.v1.tar+gzip', size_bytes: n })),
  };
}

/** The files of a Hugging Face commit, adding up to its size. */
function hubFiles(c: ComponentDetail): [string, number][] {
  const small: [string, number][] =
    c.attributes?.kind === 'dataset'
      ? [['README.md', 2_100], ['data/labels.csv', 640]]
      : [['README.md', 5_200], ['config.json', 730], ['tokenizer.json', 11.4e6]];
  const rest = c.size_bytes - small.reduce((n, [, size]) => n + size, 0);
  return [...small, [c.attributes?.kind === 'dataset' ? TICKETS : 'model.safetensors', rest]];
}

/** The folder of a Hugging Face repository: models and datasets live apart. */
const hubFolder = (c: ComponentDetail) => `${c.attributes?.kind === 'dataset' ? 'datasets' : 'models'}/${c.namespace}/${c.name}/`;

const TICKETS = 'data/train-00000-of-00001.parquet';

/** What the server reads from the demo dataset's files. */
const PREVIEWS: Record<string, DataPreview> = {
  [TICKETS]: {
    path: TICKETS,
    format: 'parquet',
    columns: [{ name: 'ticket_id', type: 'int64' }, { name: 'created_at', type: 'timestamp[ms]' }, { name: 'subject', type: 'string' }, { name: 'language', type: 'string' }, { name: 'intent', type: 'string' }],
    rows: [
      ['104211', '2026-10-02 08:14:09', 'Card payment declined twice', 'en', 'payments'],
      ['104212', '2026-10-02 08:16:41', 'Cannot sign in after password reset', 'en', 'access'],
      ['104213', '2026-10-02 08:21:30', 'Rechnung für September fehlt', 'de', 'billing'],
      ['104214', '2026-10-02 08:22:05', 'App closes when I open the map', 'en', 'bug'],
      ['104215', '2026-10-02 08:29:57', 'Cambiar la dirección de entrega', 'es', 'delivery'],
      ['104216', '2026-10-02 08:31:12', 'Please delete my account', 'en', 'privacy'],
    ],
    total_rows: 182_440,
    truncated: true,
  },
  'data/labels.csv': {
    path: 'data/labels.csv',
    format: 'csv',
    columns: [{ name: 'intent' }, { name: 'team' }],
    rows: [['payments', 'Payments'], ['access', 'Identity'], ['billing', 'Finance'], ['bug', 'Mobile'], ['delivery', 'Logistics'], ['privacy', 'Legal']],
    total_rows: -1,
    truncated: false,
  },
};

/** Where the server stores the package file of a version (internal/formats/<format>). */
function packageFile(c: ComponentDetail): string {
  const { name, version, namespace: ns = '' } = c;
  const full = ns ? `${ns}/${name}` : name;
  switch (c.format) {
    case 'npm':
      return `${full}/-/${name}-${version}.tgz`;
    case 'maven':
      return `${ns.replace(/\./g, '/')}/${name}/${version}/${name}-${version}.jar`;
    case 'pypi':
      return `packages/${name}/${name.replace(/-/g, '_')}-${version}-py3-none-any.whl`;
    case 'nuget':
      return `v3-flatcontainer/${name}/${version}/${name}.${version}.nupkg`;
    case 'ansible':
      return `collections/${ns}/${name}/${ns}-${name}-${version}.tar.gz`;
    case 'conda':
      return `linux-64/${name}-${version}-py312_0.conda`;
    case 'helm':
      return `${name}/${version}/${name}-${version}.tgz`;
    case 'cargo':
      return `crates/${name}/${version}/${name}-${version}.crate`;
    case 'composer':
      return `dists/${full}/${version}/${hex(c.id, 40)}.zip`;
    case 'mcp':
      return `servers/${full}/${version}/server.json`;
    case 'terraform':
      return `providers/${full}/${version}/terraform-provider-${name}_${version}_linux_amd64.zip`;
    case 'go':
      return `${name}/@v/${version}.zip`;
    case 'mlflow':
      return `${ns}/models/${name}/artifacts/model.pkl`;
    case 'apk':
      return `v3.22/main/x86_64/${name}-${version}.apk`;
    case 'cran':
      return `src/contrib/${name}_${version}.tar.gz`;
    case 'rubygems':
      return `gems/${name}-${version}.gem`;
    case 'apt':
      return `pool/main/${name.charAt(0)}/${name}/${name}_${version}_amd64.deb`;
    case 'rpm':
      return `9/x86_64/${name}-${version}.x86_64.rpm`;
    default:
      return full;
  }
}

/** The preview of a stored file: the path ends in the file's name inside its repository. */
function previewOf(path: string): DataPreview | undefined {
  const key = Object.keys(PREVIEWS).find((k) => path === k || path.endsWith(`/${k}`));
  return key ? { ...PREVIEWS[key]!, path } : undefined;
}

const unsafeFilesOf = (c: ComponentDetail): unknown[] => (Array.isArray(c.attributes?.unsafe_files) ? c.attributes.unsafe_files : []);

function assetsFor(c: ComponentDetail): Asset[] {
  const created = c.published_at;
  if (c.format === 'docker') {
    const layers: [string, number][] = [['manifest', 1_800], ['config', 7_400], ['layer-1', 92e6], ['layer-2', 71e6], ['layer-3', 18e6]];
    return layers.map(([p, size], i) => ({
      id: `${c.id}_a${i}`,
      path: `${c.namespace ? `${c.namespace}/` : ''}${c.name}/blobs/sha256:${hex(`${c.id}${p}`)}`,
      kind: i < 2 ? 'metadata' : 'content',
      blob_digest: `sha256:${hex(`${c.id}${p}`)}`,
      content_type: i === 0 ? 'application/vnd.oci.image.manifest.v1+json' : 'application/vnd.oci.image.layer.v1.tar+gzip',
      size_bytes: size,
      created_at: created,
      last_downloaded_at: null,
    }));
  }
  const file = packageFile(c);
  const sha = c.checksums.sha256 ?? hex(c.id);
  if (c.format === 'mlflow') {
    // A logged model: its MLmodel, environment and the pickled model, scanned on upload.
    const dir = file.slice(0, file.lastIndexOf('/') + 1);
    const small: [string, number][] = [['MLmodel', 512], ['conda.yaml', 268], ['python_env.yaml', 122], ['requirements.txt', 96]];
    const files: [string, number][] = [...small, ['model.pkl', c.size_bytes - small.reduce((n, [, size]) => n + size, 0)]];
    return files.map(([name, size], i) => ({
      id: `${c.id}_a${i}`,
      path: `${dir}${name}`,
      kind: 'content',
      blob_digest: `sha256:${hex(`${c.id}${name}`)}`,
      content_type: name === 'model.pkl' ? 'application/octet-stream' : 'text/plain',
      size_bytes: size,
      checksums: { sha256: hex(`${c.id}${name}`) },
      download_url: `${BASE_URL}/repository/${c.repository}/${dir}${name}`,
      created_at: created,
      last_downloaded_at: c.last_downloaded_at ?? null,
      ...(name === 'model.pkl' && unsafeFilesOf(c).length ? { model_scan: MLFLOW_SCAN } : {}),
    }));
  }
  if (c.format === 'huggingface') {
    return hubFiles(c).map(([path, size], i) => ({
      id: `${c.id}_a${i}`,
      path: `${hubFolder(c)}${c.version}/${path}`,
      kind: 'content',
      blob_digest: `sha256:${hex(`${c.id}${path}`)}`,
      content_type: 'application/octet-stream',
      size_bytes: size,
      checksums: { sha256: hex(`${c.id}${path}`) },
      created_at: created,
      last_downloaded_at: c.last_downloaded_at ?? null,
    }));
  }
  return [
    {
      id: `${c.id}_a0`,
      path: file,
      kind: 'content',
      blob_digest: `sha256:${sha}`,
      content_type: 'application/octet-stream',
      size_bytes: c.size_bytes,
      checksums: { sha256: sha },
      download_url: `${BASE_URL}/repository/${c.repository}/${file}`,
      created_at: created,
      last_downloaded_at: c.last_downloaded_at ?? null,
    },
  ];
}

function initialState() {
  const now = Date.now();
  const components = SEEDS.map((s) => toDetail(s, now));
  // A release candidate in docker-staging whose promotion to docker-prod waits for approval.
  const prod = components.find((c) => c.repository === 'docker-prod' && c.name === 'payments-api');
  const waiting = prod && { ...prod, id: 'c_8815', version: '2.15.0', repository: 'docker-staging' };
  if (waiting) components.push(waiting);
  return {
    components,
    blobStores: blobStores.map((b) => ({ ...b })),
    deletedAssets: new Set<string>(),
    // docker-prod needs a second person's approval: one promotion waits for it.
    promotions: waiting
      ? [
          {
            id: '0b4f6f0e-1f6a-4b9a-9d0e-5c2a7c1e9a01',
            component_id: waiting.id,
            namespace: waiting.namespace,
            name: waiting.name,
            version: waiting.version,
            format: 'docker',
            from: waiting.repository,
            to: 'docker-prod',
            move: false,
            max_severity: 'high',
            status: 'pending' as PendingPromotion['status'],
            note: 'Release 2026.11, passed staging tests',
            requested_by: 'a.karimov',
            requested_at: new Date(now - 35 * 60_000).toISOString(),
          } as PendingPromotion,
        ]
      : ([] as PendingPromotion[]),
  };
}

let state = initialState();

export function resetCatalogState(): void {
  state = initialState();
}

export const catalogState = {
  get components(): readonly ComponentDetail[] {
    return state.components;
  },
  get blobStores(): readonly BlobStore[] {
    return state.blobStores;
  },
  get deletedAssets(): ReadonlySet<string> {
    return state.deletedAssets;
  },
};

const error = (status: number, body: ApiError) => HttpResponse.json(body, { status });

const offsetOf = (cursor: string | null) => {
  const m = cursor ? /^o(\d+)$/.exec(cursor) : null;
  return m ? Number(m[1]) : 0;
};
function page<T>(rows: T[], params: URLSearchParams, defLimit = 50) {
  const limit = Math.min(1000, Math.max(1, Number(params.get('limit') ?? defLimit)));
  const offset = offsetOf(params.get('cursor'));
  return { items: rows.slice(offset, offset + limit), next_cursor: offset + limit < rows.length ? `o${offset + limit}` : null };
}

const toPublished = (c: ComponentDetail): PublishedComponent => ({
  id: c.id,
  format: c.format,
  namespace: c.namespace,
  name: c.name,
  version: c.version,
  repository: c.repository,
  publisher: c.publisher,
  published_at: c.published_at,
  scan: c.scan,
  download_count: c.download_count,
  last_downloaded_at: c.last_downloaded_at,
});

const byNewest = (a: { published_at: string }, b: { published_at: string }) => b.published_at.localeCompare(a.published_at);
const pkgKey = (c: ComponentDetail) => `${c.repository}\u0000${c.namespace ?? ''}\u0000${c.name}`;

function coordinates(c: ComponentDetail): string {
  const full = c.namespace ? (c.format === 'maven' ? `${c.namespace}:${c.name}` : `${c.namespace}/${c.name}`) : c.name;
  if (!c.version) return full;
  return c.format === 'maven' || c.format === 'docker' ? `${full}:${c.version}` : c.format === 'pypi' ? `${full}==${c.version}` : `${full}@${c.version}`;
}

/** A small version of the server's search: prefix-ish text match, qualifiers, facets that ignore their own filter. */
function runSearch(q: string, sort: string, readable: Set<string>) {
  const toks = tokenize(q);
  const words = toks.filter((t) => !t.key).map((t) => t.text.toLowerCase());
  const values = (k: string) => toks.filter((t) => t.key === k).map((t) => (t.value ?? '').toLowerCase());
  const formats = values('format');
  const repos = toks.filter((t) => t.key === 'repo').map((t) => t.value ?? '');
  const security = values('security');
  const shas = values('sha256');
  for (const s of shas) if (!/^[0-9a-f]{4,64}$/.test(s)) throw new Error(`sha256:${s}: want 4 to 64 hex digits`);
  for (const s of security) if (!['pending', 'clean', 'findings', 'quarantined', 'failed', 'unsupported'].includes(s)) {
    throw new Error(`security:${s}: want pending, clean, findings, quarantined, failed or unsupported`);
  }

  const match = (c: ComponentDetail, skip: string) =>
    readable.has(c.repository) &&
    words.every((w) => `${c.namespace}/${c.name}`.toLowerCase().includes(w)) &&
    (skip === 'format' || !formats.length || formats.includes(c.format)) &&
    (skip === 'repo' || !repos.length || repos.includes(c.repository)) &&
    (skip === 'security' || !security.length || security.includes(c.scan.state)) &&
    (!shas.length || assetsFor(c).some((a) => shas.some((s) => a.blob_digest.startsWith(`sha256:${s}`))));

  const group = (skip: string) => {
    const g = new Map<string, ComponentDetail[]>();
    for (const c of state.components) {
      if (!match(c, skip)) continue;
      g.set(pkgKey(c), [...(g.get(pkgKey(c)) ?? []), c]);
    }
    return [...g.values()].map((cs) => ({ newest: [...cs].sort(byNewest)[0]!, versions: cs.length, downloads: cs.reduce((n, c) => n + (c.download_count ?? 0), 0) }));
  };
  const facet = (skip: string, value: (c: ComponentDetail) => string): FacetValue[] => {
    const counts = new Map<string, number>();
    for (const p of group(skip)) counts.set(value(p.newest), (counts.get(value(p.newest)) ?? 0) + 1);
    return [...counts].map(([v, count]) => ({ value: v, count })).sort((a, b) => b.count - a.count || a.value.localeCompare(b.value));
  };

  const hits: SearchHit[] = group('').map(({ newest: c, versions, downloads }) => ({
    component_id: c.id,
    format: c.format,
    coordinates: coordinates(c),
    namespace: c.namespace,
    name: c.name,
    version: c.version,
    repository: c.repository,
    versions,
    downloads,
    security: c.scan.state,
    published_at: c.published_at,
  }));
  hits.sort((a, b) =>
    sort === '-downloads' ? b.downloads - a.downloads : sort === '-published_at' ? (b.published_at ?? '').localeCompare(a.published_at ?? '') : a.coordinates.localeCompare(b.coordinates),
  );
  return {
    hits,
    facets: {
      format: facet('format', (c) => c.format),
      security: facet('security', (c) => c.scan.state),
      repository: facet('repo', (c) => c.repository),
    },
  };
}


/* ---------------------------------------------------------------- browse */

interface StoredAsset extends Asset {
  repository: string;
  component?: ComponentDetail;
}

/** Every file of a component as the browser sees it, with the metadata files a real server keeps next to them. */
function browseAssets(c: ComponentDetail): StoredAsset[] {
  const own: StoredAsset[] = assetsFor(c).map((a) => ({ ...a, repository: c.repository, component: c }));
  const meta = (path: string, ct = 'application/json'): StoredAsset => ({
    id: `${c.id}_m_${hex(path, 8)}`,
    path,
    kind: 'metadata',
    blob_digest: `sha256:${hex(path)}`,
    content_type: ct,
    size_bytes: 900,
    created_at: c.published_at,
    last_downloaded_at: null,
    download_url: `${BASE_URL}/repository/${c.repository}/${path}`,
    repository: c.repository,
  });
  const full = c.namespace ? `${c.namespace}/${c.name}` : c.name;
  switch (c.format) {
    case 'npm':
      return [...own, { ...meta(`${full}/-/meta/${c.version}.json`), component: c }, meta(`${full}/-/package.json`)];
    case 'maven':
      return [...own, meta(`${(c.namespace ?? '').replace(/\./g, '/')}/${c.name}/maven-metadata.xml`, 'application/xml')];
    case 'docker': {
      const manifest: StoredAsset = { ...meta(`${full}/manifests/${c.version}`, 'application/vnd.oci.image.manifest.v1+json'), kind: 'content', component: c };
      return [...own, manifest].map((a) => ({ ...a, download_url: undefined }));
    }
    case 'nuget': {
      const spec: StoredAsset = { ...meta(`v3-flatcontainer/${c.name}/${c.version}/${c.name}.nuspec`, 'application/xml'), kind: 'content', component: c };
      return [...own, spec];
    }
    default:
      return own;
  }
}

function storedAssets(repo: string): StoredAsset[] {
  const seen = new Map<string, StoredAsset>();
  for (const c of state.components) {
    if (c.repository !== repo) continue;
    for (const a of browseAssets(c)) if (!state.deletedAssets.has(a.id)) seen.set(a.path, a);
  }
  return [...seen.values()];
}

const BROWSE_ROOT: Partial<Record<string, string>> = { nuget: 'v3-flatcontainer/', pypi: 'packages/', cargo: 'crates/', ansible: 'collections/', composer: 'dists/', mcp: 'servers/' };

/** Formats without package folders: their packages view lists names at the root. */
const BY_NAME = new Set(['apk', 'apt', 'rpm', 'rubygems', 'conda', 'cran']);
/** Formats with a folder per version inside the package's folder. */
const VERSION_FOLDERS = new Set(['maven', 'nuget', 'helm', 'cargo', 'composer', 'mcp', 'huggingface', 'terraform']);

/** The server's mapping from a browse tree folder to a storage folder. */
function storageDir(format: string, tree: string): string {
  const root = BROWSE_ROOT[format] ?? '';
  if (format !== 'npm' || !tree) return root + tree;
  const segs = tree.replace(/\/$/, '').split('/');
  const n = segs[0]!.startsWith('@') ? 2 : 1;
  if (segs.length < n) return tree;
  return `${segs.slice(0, n).join('/')}/-/${segs.length > n ? `${segs.slice(n).join('/')}/` : ''}`;
}

function folderKind(format: string, tree: string, c: ComponentDetail | undefined): BrowseEntry['kind'] {
  if (!c) return 'folder';
  const pkg = packageFolder(format, c);
  if (pkg && tree.toLowerCase() === pkg.toLowerCase()) return 'package';
  if (VERSION_FOLDERS.has(format) && tree.toLowerCase() === `${pkg}${c.version}/`.toLowerCase()) return 'version';
  return 'folder';
}

function browse(repos: readonly Repository[], name: string, tree: string, params: URLSearchParams) {
  const repo = repos.find((r) => r.name === name)!;
  const sources = repo.type === 'group' ? (repo.config.group?.members ?? []).filter((m) => repos.some((r) => r.name === m)) : [repo.name];
  const dir = storageDir(repo.format, tree);
  const byKey = new Map<string, { entry: BrowseEntry; first?: ComponentDetail }>();
  for (const src of sources) {
    const files = storedAssets(src)
      .filter((a) => a.path.startsWith(dir))
      .sort((a, b) => (a.path < b.path ? -1 : 1));
    for (const a of files) {
      const rest = a.path.slice(dir.length);
      const slash = rest.indexOf('/');
      const folder = slash >= 0;
      const childName = folder ? rest.slice(0, slash) : rest;
      const key = folder ? `${childName}/` : childName;
      const hit = byKey.get(key);
      if (hit) {
        if (hit.entry.repositories && !hit.entry.repositories.includes(src)) hit.entry.repositories.push(src);
        if (folder && !hit.first && a.component) hit.first = a.component;
        continue;
      }
      const entry: BrowseEntry = {
        name: childName,
        path: tree + key,
        kind: folder ? 'folder' : 'asset',
        repository: src,
        ...(repo.type === 'group' ? { repositories: [src] } : {}),
      };
      if (!folder) {
        entry.asset = {
          id: a.id,
          path: a.path,
          kind: a.kind,
          content_type: a.content_type,
          size_bytes: a.size_bytes,
          created_at: a.created_at,
          updated_at: a.created_at,
          last_downloaded_at: a.last_downloaded_at ?? null,
          download_count: 0,
        };
        if (a.component) entry.component = { id: a.component.id, namespace: a.component.namespace ?? '', name: a.component.name, version: a.component.version };
      }
      byKey.set(key, { entry, first: folder ? a.component : undefined });
    }
  }
  const packagesView = params.get('view') === 'packages' && repo.format !== 'raw';
  if (packagesView && BY_NAME.has(repo.format)) {
    // No package folders in pool/ paths: one entry per package name at the root.
    const names = new Map<string, BrowseEntry>();
    if (!tree) {
      for (const c of [...state.components].sort(byNewest)) {
        if (!sources.includes(c.repository) || names.has(c.name)) continue;
        names.set(c.name, { name: c.name, path: `${c.name}/`, kind: 'package', repository: c.repository, component: { id: c.id, namespace: '', name: c.name, version: c.version } });
      }
    }
    const rows = [...names.values()].sort((a, b) => (a.name < b.name ? -1 : 1));
    return { repository: repo.name, format: repo.format, path: tree, ...page(rows, params, 50) };
  }
  const rows = [...byKey.entries()]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    // The packages view: no files, no folder without a package, nothing inside a package.
    .filter(([, { entry, first }]) => !packagesView || (entry.kind === 'folder' && first && !insidePackage(repo.format, entry.path, first)))
    .map(([, { entry, first }]) => {
      if (entry.kind !== 'folder') return entry;
      const kind = folderKind(repo.format, entry.path, first);
      return kind === 'folder' || !first ? entry : { ...entry, kind, component: { id: first.id, namespace: first.namespace ?? '', name: first.name, version: first.version } };
    });
  return { repository: repo.name, format: repo.format, path: tree, ...page(rows, params, 50) };
}

/** The tree folder of c's package ("" when the format has none). */
function packageFolder(format: string, c: ComponentDetail): string {
  const full = c.namespace ? `${c.namespace}/${c.name}` : c.name;
  switch (format) {
    case 'maven':
      return `${(c.namespace ?? '').replace(/\./g, '/')}/${c.name}/`;
    case 'huggingface':
      return hubFolder(c);
    case 'terraform':
      return `providers/${full}/`;
    case 'mlflow':
      return `${c.namespace}/models/${c.name}/`;
    case 'npm':
    case 'docker':
    case 'nuget':
    case 'pypi':
    case 'helm':
    case 'go':
    case 'cargo':
    case 'ansible':
    case 'composer':
    case 'mcp':
      return `${full}/`;
    default:
      return '';
  }
}

/** Whether a tree folder lies inside c's own package folder (its versions and files). */
function insidePackage(format: string, tree: string, c: ComponentDetail): boolean {
  const pkg = packageFolder(format, c).toLowerCase();
  return !!pkg && tree.length > pkg.length && tree.toLowerCase().startsWith(pkg);
}

function findAsset(id: string, readable: string[]): StoredAsset | undefined {
  for (const c of state.components) {
    if (!readable.includes(c.repository)) continue;
    const a = browseAssets(c).find((x) => x.id === id && !state.deletedAssets.has(x.id));
    if (a) return a;
  }
  return undefined;
}

function assetDetail(a: StoredAsset, repos: readonly Repository[]): AssetDetail {
  const repo = repos.find((r) => r.name === a.repository);
  const sha = a.blob_digest.replace(/^sha256:/, '');
  return {
    id: a.id,
    path: a.path,
    repository: a.repository,
    repository_type: repo?.type ?? 'hosted',
    format: repo?.format ?? 'raw',
    kind: a.kind,
    content_type: a.content_type,
    size_bytes: a.size_bytes,
    blob_digest: a.blob_digest,
    checksums: { sha256: sha, ...(a.kind === 'content' ? { sha1: hex(`${a.id}sha1`, 40) } : {}) },
    created_at: a.created_at,
    updated_at: a.created_at,
    blob_created_at: a.created_at,
    last_downloaded_at: a.last_downloaded_at ?? null,
    download_count: a.component?.download_count ?? 0,
    cached_from_remote: repo?.type === 'proxy',
    ...(repo?.type === 'proxy' && repo.config.proxy?.remote_url ? { remote_url: repo.config.proxy.remote_url } : {}),
    ...(a.component ? { component: { id: a.component.id, namespace: a.component.namespace ?? '', name: a.component.name, version: a.component.version } } : {}),
    ...(a.download_url ? { download_url: a.download_url } : {}),
  };
}

const UI_KIT_README = `# Acme UI kit

[![Build](https://ci.example.com/acme/ui-kit/badge.svg)](https://ci.example.com/acme/ui-kit)
[![npm](http://img.example.com/npm/v/@acme/ui-kit.svg)](https://npm.example.com/package/@acme/ui-kit)
[![Coverage](https://img.example.com/coverage/acme/ui-kit.svg)](https://coverage.example.com/acme/ui-kit)
![Offline](https://offline.example.com/badge.svg)

<p align="center"><img src="docs/screenshot.svg" alt="Screenshot" width="420"></p>

React components for **Acme** products. See [the design system](https://design.example.com) for guidelines.

## Install

\`\`\`sh
npm install @acme/ui-kit
\`\`\`

| Component | Status |
| --- | --- |
| Button | stable |
| Table | beta |
`;

/** A signed README image URL as the server issues them (the mock accepts any signature). */
const imageURL = (componentID: string, kind: 'u' | 'p', source: string) =>
  `/api/v1/components/${componentID}/readme-images/mock-signature?${new URLSearchParams({ [kind]: source })}`;

/**
 * @acme/ui-kit's facts and README. Exported for the test that adds hostile
 * markup to it; the README here is what the public demo shows.
 */
export function uiKitInfo(id: string): ComponentInfo {
  return {
    description: 'Acme UI components',
    licenses: ['MIT'],
    keywords: ['react', 'ui', 'components'],
    homepage: 'https://ui.example.com',
    readme: {
      format: 'markdown',
      // The public demo leaves out the badge whose host is down, so its console stays clean.
      content: import.meta.env.VITE_DEMO === 'true' ? UI_KIT_README.replace('![Offline](https://offline.example.com/badge.svg)\n', '') : UI_KIT_README,
      source: 'README in the version manifest',
      truncated: false,
      images: {
        'https://ci.example.com/acme/ui-kit/badge.svg': imageURL(id, 'u', 'https://ci.example.com/acme/ui-kit/badge.svg'),
        'http://img.example.com/npm/v/@acme/ui-kit.svg': imageURL(id, 'u', 'https://img.example.com/npm/v/@acme/ui-kit.svg'),
        'https://img.example.com/coverage/acme/ui-kit.svg': imageURL(id, 'u', 'https://img.example.com/coverage/acme/ui-kit.svg'),
        'https://offline.example.com/badge.svg': imageURL(id, 'u', 'https://offline.example.com/badge.svg'),
        'docs/screenshot.svg': imageURL(id, 'p', 'package/docs/screenshot.svg'),
      },
    },
    readme_images: 'proxy',
  };
}

function componentInfo(c: ComponentDetail): ComponentInfo {
  switch (c.id) {
    case 'c_311':
    case 'c_309':
      return uiKitInfo(c.id);
    case 'c_ledger':
      return { description: 'Double-entry ledger engine', licenses: ['Apache License 2.0'], keywords: [], readme_images: 'proxy' };
    case 'c_1207':
      return {
        description: 'ML helpers',
        licenses: ['BSD-3-Clause'],
        keywords: ['ml'],
        readme: { format: 'text', content: 'acme-ml-utils\n=============\n\nHelpers for model training.', source: 'the long description in the upload metadata', truncated: false, images: {} },
        readme_images: 'proxy',
      };
    case 'c_nuget':
      return {
        description: 'Shared .NET primitives',
        licenses: ['Apache-2.0'],
        keywords: ['acme', 'core'],
        readme: {
          format: 'markdown',
          content: '## Acme.Core\n\n![Acme.Core](images/banner.svg)\n\nShared primitives.',
          source: 'docs/README.md in the .nupkg',
          truncated: false,
          images: { 'images/banner.svg': imageURL(c.id, 'p', 'docs/images/banner.svg') },
        },
        icon_url: imageURL(c.id, 'p', 'icon.svg'),
        readme_images: 'proxy',
      };
    default:
      return { licenses: [], keywords: [], readme_images: 'proxy' };
  }
}

/** Shields-style badge for the mock image host. */
function badgeSVG(label: string, value: string, color: string): string {
  const w1 = 6 + label.length * 7;
  const w2 = 6 + value.length * 7;
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${w1 + w2}" height="20" role="img" aria-label="${label}: ${value}">
<rect width="${w1}" height="20" fill="#555"/><rect x="${w1}" width="${w2}" height="20" fill="${color}"/>
<g fill="#fff" font-family="Verdana,sans-serif" font-size="11"><text x="${w1 / 2}" y="14" text-anchor="middle">${label}</text><text x="${w1 + w2 / 2}" y="14" text-anchor="middle">${value}</text></g></svg>`;
}

/** The images the mock README image endpoint serves, by source. */
function mockImage(kind: string, source: string): string | null {
  if (kind === 'p') {
    if (source.endsWith('icon.svg')) {
      return '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="64" viewBox="0 0 64 64"><rect width="64" height="64" rx="14" fill="#512bd4"/><path d="M18 42V22h6l10 13V22h6v20h-6L24 29v13z" fill="#fff"/></svg>';
    }
    if (source.endsWith('.svg')) {
      return '<svg xmlns="http://www.w3.org/2000/svg" width="840" height="300" viewBox="0 0 840 300"><rect width="840" height="300" rx="18" fill="#eef3f8"/><rect x="40" y="40" width="240" height="44" rx="10" fill="#2f6fb3"/><rect x="40" y="110" width="760" height="20" rx="6" fill="#c9d6e3"/><rect x="40" y="146" width="620" height="20" rx="6" fill="#c9d6e3"/><rect x="40" y="200" width="160" height="56" rx="12" fill="#1f8a5b"/><rect x="220" y="200" width="160" height="56" rx="12" fill="#fff" stroke="#c9d6e3" stroke-width="2"/></svg>';
    }
    return null;
  }
  if (source.includes('offline.example.com')) return null;
  if (source.includes('/badge.svg')) return badgeSVG('build', 'passing', '#4c1');
  if (source.includes('/npm/')) return badgeSVG('npm', 'v5.3.1', '#007ec6');
  if (source.includes('/coverage/')) return badgeSVG('coverage', '94%', '#97ca00');
  return null;
}

const STORE_NAME = /^[a-z0-9][a-z0-9-]{1,62}$/;

/** Handlers; `guard` is the session/CSRF check shared with the other mock handlers. */
export function catalogHandlers(guard: Guard, readableRepos: () => string[], repositories: () => readonly Repository[] = () => []) {
  const withGuard =
    (resolver: HttpResponseResolver, mutating = false): HttpResponseResolver =>
    (info) =>
      guard(info.request, mutating) ?? resolver(info);

  const find = (id: string) => state.components.find((c) => c.id === id && readableRepos().includes(c.repository));

  return [
    http.get(
      api('/components'),
      withGuard(({ request }) => {
        const p = new URL(request.url).searchParams;
        const repository = p.get('repository');
        const name = p.get('name');
        // Without these filters, the overview's "recently published" handler answers.
        if (!repository && !name) return undefined;
        const rows = state.components
          .filter((c) => readableRepos().includes(c.repository))
          .filter((c) => (!repository || c.repository === repository) && (!name || c.name === name))
          .sort(byNewest)
          .map(toPublished);
        return HttpResponse.json(page(rows, p));
      }),
    ),

    http.get(
      api('/components/:id'),
      withGuard(({ params }) => {
        const c = find(String(params.id));
        return c ? HttpResponse.json(c) : error(404, { code: 'not_found', message: `component ${String(params.id)} not found` });
      }),
    ),

    http.delete(
      api('/components/:id'),
      withGuard(({ params }) => {
        const c = find(String(params.id));
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        state.components = state.components.filter((x) => x.id !== c.id);
        return new HttpResponse(null, { status: 204 });
      }, true),
    ),

    // GET /components/{id}/sbom: a CycloneDX document describing the version.
    http.get(
      api('/components/:id/sbom'),
      withGuard(({ params }) => {
        const c = find(String(params.id));
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        return HttpResponse.json(
          {
            bomFormat: 'CycloneDX',
            specVersion: '1.6',
            version: 1,
            metadata: { component: { type: 'library', name: c.name, version: c.version } },
            components: [],
          },
          { headers: { 'Content-Type': 'application/vnd.cyclonedx+json' } },
        );
      }),
    ),

    // GET /components/{id}/preview: the first rows of a data file.
    http.get(
      api('/components/:id/preview'),
      withGuard(({ request, params }) => {
        const c = find(String(params.id));
        const path = new URL(request.url).searchParams.get('path') ?? '';
        const preview = c?.attributes?.kind === 'dataset' ? previewOf(path) : undefined;
        if (!preview) return error(404, { code: 'not_found', message: 'file not found' });
        return HttpResponse.json(preview);
      }),
    ),

    // GET /assets/{id}/preview: the same, for a file opened by itself.
    http.get(
      api('/assets/:id/preview'),
      withGuard(({ params }) => {
        const asset = state.components.flatMap(assetsFor).find((x) => x.id === String(params.id));
        const preview = asset && previewOf(asset.path);
        if (!preview) return error(404, { code: 'not_found', message: 'file not found' });
        return HttpResponse.json(preview);
      }),
    ),

    // GET /components/{id}/lineage: the classifier's card names Qwen3-0.6B as its base.
    http.get(
      api('/components/:id/lineage'),
      withGuard(({ params }) => {
        const c = find(String(params.id));
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        const link = (m: ComponentDetail) => ({ component_id: m.id, repository: m.repository, namespace: m.namespace, name: m.name, version: m.version, created_at: m.published_at });
        const base = find('c_hf_qwen');
        const tuned = find('c_hf_intent');
        return HttpResponse.json({
          bases: c.id === 'c_hf_intent' ? [{ name: 'Qwen/Qwen3-0.6B', relation: 'finetune', models: base ? [link(base)] : [] }] : [],
          derivatives: c.id === 'c_hf_qwen' && tuned ? [{ ...link(tuned), relation: 'finetune' }] : [],
        });
      }),
    ),

    // GET /components/{id}/dependents: the docker images whose SBOM lists the package, and who pulled it.
    http.get(
      api('/components/:id/dependents'),
      withGuard(({ params }) => {
        const c = find(String(params.id));
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        const images = state.components.filter((x) => x.format === 'docker').slice(0, 2);
        return HttpResponse.json({
          component_id: c.id,
          package_url: `pkg:${c.format}/${c.namespace ? `${c.namespace}/` : ''}${c.name}@${c.version}`,
          items: images.map((x, i) => ({
            component_id: x.id,
            repository: x.repository,
            namespace: x.namespace,
            name: x.name,
            version: x.version,
            sources: i === 0 ? ['findings', 'sbom'] : ['sbom'],
          })),
          sbom_images: 6,
          pulls: {
            component_id: c.id,
            window_days: 7,
            pulls: 42,
            clients: 2,
            pulls_since: '2026-11-01',
            items: [
              { label: 'ci-publisher', principal: 'ci-publisher', kind: 'service_account', address: '10.0.4.12', agent: 'npm', pulls: 40, last_at: new Date().toISOString() },
              { label: '10.0.9.3 · Browser', principal: null, kind: 'anonymous', address: '10.0.9.3', agent: 'Browser', pulls: 2, last_at: new Date().toISOString() },
            ],
          },
        });
      }),
    ),

    // POST /components/{id}:promote: a copy of the version in another hosted repository of its format.
    http.post(
      api('/components/:idAction'),
      withGuard(async ({ params, request }) => {
        const [id, action] = String(params.idAction).split(':');
        if (action !== 'promote') return undefined; // other actions (:scan) belong to other handlers
        const c = find(id ?? '');
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        const body = (await request.json()) as { repository?: string; move?: boolean };
        const target = repositories().find((r) => r.name === body.repository);
        if (!target) return error(404, { code: 'not_found', message: `repository ${body.repository} not found` });
        if (target.type !== 'hosted' || target.format !== c.format || target.name === c.repository) {
          return error(400, { code: 'invalid_argument', message: `promote into another hosted ${c.format} repository` });
        }
        if (target.config.hosted?.promotion_approval) {
          const open = state.promotions.find((p) => p.component_id === c.id && p.to === target.name && p.status === 'pending');
          const req: PendingPromotion = open ?? {
            id: crypto.randomUUID(), component_id: c.id, namespace: c.namespace, name: c.name, version: c.version, format: c.format,
            from: c.repository, to: target.name, move: !!body.move, status: 'pending', note: (body as { note?: string }).note ?? '',
            requested_by: 'd.ismoilov', requested_at: new Date().toISOString(),
          };
          if (!open) state.promotions = [req, ...state.promotions];
          return HttpResponse.json(
            { component: { id: c.id, repository_id: target.id, repository: c.repository, format: c.format, name: c.name, version: c.version }, from: c.repository, to: target.name, assets: 0, bytes_copied: 0, moved: false, pending: true, request: req },
            { status: 202 },
          );
        }
        const copy = { ...c, id: `${c.id}-${target.name}`, repository: target.name, published_at: new Date().toISOString() };
        state.components = [...state.components.filter((x) => x.id !== copy.id), copy];
        if (body.move) state.components = state.components.filter((x) => x.id !== c.id);
        return HttpResponse.json({
          component: { id: copy.id, repository_id: target.id, repository: target.name, format: c.format, namespace: c.namespace, name: c.name, version: c.version },
          from: c.repository,
          to: target.name,
          assets: 2,
          bytes_copied: 0,
          moved: !!body.move,
        });
      }, true),
    ),

    http.get(
      api('/promotion-requests'),
      withGuard(({ request }) => {
        const status = new URL(request.url).searchParams.get('status') ?? 'pending';
        const items = state.promotions.filter((p) => (status === 'all' || p.status === status) && readableRepos().includes(p.to));
        return HttpResponse.json({ items });
      }),
    ),

    http.post(
      api('/promotion-requests/:id/:decision'),
      withGuard(({ params }) => {
        const p = state.promotions.find((x) => x.id === params.id);
        if (!p) return error(404, { code: 'not_found', message: 'promotion request not found' });
        if (p.status !== 'pending') return error(409, { code: 'conflict', message: `promotion request is ${p.status}` });
        const approve = params.decision === 'approve';
        if (approve && p.requested_by === 'd.ismoilov') return error(403, { code: 'forbidden', message: 'a promotion is approved by someone other than who asked for it' });
        const decided: PendingPromotion = { ...p, status: approve ? 'approved' : 'rejected', decided_by: 'd.ismoilov', decided_at: new Date().toISOString() };
        state.promotions = state.promotions.map((x) => (x.id === p.id ? decided : x));
        if (approve) {
          const c = find(p.component_id);
          if (c) state.components = [...state.components, { ...c, id: `${c.id}-${p.to}`, repository: p.to, published_at: new Date().toISOString() }];
          return HttpResponse.json({ from: p.from, to: p.to, assets: 2, bytes_copied: 0, moved: false, request: decided, component: { id: p.component_id, repository_id: '', format: p.format, name: p.name, version: p.version } });
        }
        return HttpResponse.json(decided);
      }, true),
    ),

    http.get(
      api('/components/:id/versions'),
      withGuard(({ params, request }) => {
        const c = find(String(params.id));
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        const rows = state.components
          .filter((x) => pkgKey(x) === pkgKey(c))
          .sort(byNewest)
          .map((x) => ({ ...toPublished(x), size_bytes: x.size_bytes }));
        return HttpResponse.json(page(rows, new URL(request.url).searchParams));
      }),
    ),

    http.get(
      api('/components/:id/assets'),
      withGuard(({ params, request }) => {
        const c = find(String(params.id));
        if (!c) return error(404, { code: 'not_found', message: 'component not found' });
        return HttpResponse.json(page(assetsFor(c), new URL(request.url).searchParams));
      }),
    ),

    http.get(
      api('/components/:id/info'),
      withGuard(({ params }) => {
        const c = find(String(params.id));
        return c ? HttpResponse.json(componentInfo(c)) : error(404, { code: 'not_found', message: 'component not found' });
      }),
    ),

    http.get(
      api('/components/:id/readme-images/:sig'),
      withGuard(({ params, request }) => {
        if (!find(String(params.id))) return error(404, { code: 'not_found', message: 'component not found' });
        const q = new URL(request.url).searchParams;
        const kind = q.has('u') ? 'u' : 'p';
        const svg = mockImage(kind, q.get(kind) ?? '');
        if (!svg) return error(404, { code: 'image_unavailable', message: 'the image could not be loaded from its host' });
        return new HttpResponse(svg, {
          headers: {
            'Content-Type': 'image/svg+xml',
            'Content-Security-Policy': "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; sandbox",
            'X-Content-Type-Options': 'nosniff',
          },
        });
      }),
    ),

    http.get(
      api('/repositories/:name/browse'),
      withGuard(({ params, request }) => {
        const name = String(params.name);
        if (!readableRepos().includes(name)) return error(404, { code: 'not_found', message: `repository "${name}" not found` });
        const p = new URL(request.url).searchParams;
        let tree = (p.get('path') ?? '').replace(/^\/+/, '');
        if (tree && !tree.endsWith('/')) tree += '/';
        const repos = repositories().filter((r) => readableRepos().includes(r.name));
        return HttpResponse.json(browse(repos, name, tree, p));
      }),
    ),

    http.get(
      api('/assets/:id'),
      withGuard(({ params }) => {
        const a = findAsset(String(params.id), readableRepos());
        return a ? HttpResponse.json(assetDetail(a, repositories())) : error(404, { code: 'not_found', message: 'asset not found' });
      }),
    ),

    http.delete(
      api('/assets/:id'),
      withGuard(({ params }) => {
        const a = findAsset(String(params.id), readableRepos());
        if (!a) return error(404, { code: 'not_found', message: 'asset not found' });
        state.deletedAssets.add(a.id);
        // The last file of a version takes the version with it.
        const c = a.component;
        if (c && browseAssets(c).filter((x) => x.component).every((x) => state.deletedAssets.has(x.id))) {
          state.components = state.components.filter((x) => x.id !== c.id);
        }
        return new HttpResponse(null, { status: 204 });
      }, true),
    ),


    http.get(
      api('/search'),
      withGuard(({ request }) => {
        const p = new URL(request.url).searchParams;
        try {
          const { hits, facets } = runSearch(p.get('q') ?? '', p.get('sort') ?? 'relevance', new Set(readableRepos()));
          return HttpResponse.json({ ...page(hits, p, 50), total: hits.length, facets });
        } catch (e) {
          return error(400, { code: 'invalid_argument', message: (e as Error).message });
        }
      }),
    ),

    http.get(
      api('/blob-stores'),
      withGuard(() => {
        const base = blobStoreList();
        return HttpResponse.json({ ...base, items: state.blobStores });
      }),
    ),

    http.get(
      api('/blob-stores/:name'),
      withGuard(({ params }) => {
        const s = state.blobStores.find((b) => b.name === params.name);
        return s ? HttpResponse.json(s) : error(404, { code: 'not_found', message: `blob store "${String(params.name)}" not found` });
      }),
    ),

    http.put(
      api('/blob-stores/:name'),
      withGuard(async ({ request, params }) => {
        const old = state.blobStores.find((b) => b.name === params.name);
        if (!old) return error(404, { code: 'not_found', message: `blob store "${String(params.name)}" not found` });
        const body = (await request.json()) as BlobStoreInput;
        if ((body.name && body.name !== old.name) || (body.kind && body.kind !== old.kind)) {
          return error(400, { code: 'invalid_argument', message: 'blob store name and kind cannot be changed' });
        }
        if (body.soft_quota_bytes != null && body.soft_quota_bytes <= 0) {
          return error(400, { code: 'invalid_argument', message: 'soft_quota_bytes must be positive' });
        }
        // Left-out sections keep their values; a missing quota removes it (as the server does).
        let s3 = old.s3;
        if (body.s3) {
          const cur = old.s3 ?? { bucket: '' };
          const moved = body.s3.bucket !== cur.bucket || (body.s3.prefix ?? '') !== (cur.prefix ?? '') || (body.s3.endpoint ?? '') !== (cur.endpoint ?? '');
          const changed = moved || (body.s3.access_key_id ?? '') !== (cur.access_key_id ?? '') || !!body.s3.secret_access_key ||
            (body.s3.region ?? '') !== (cur.region ?? '') || !!body.s3.use_path_style !== !!cur.use_path_style;
          if (old.from_config && changed) {
            return error(400, { code: 'invalid_argument', message: `blob store "${old.name}" is defined by the server configuration; change it there` });
          }
          if (moved && (old.repository_count > 0 || old.blob_count > 0)) {
            return error(409, { code: 'in_use', message: `blob store "${old.name}" holds repositories or blobs, so its location cannot change` });
          }
          s3 = { ...body.s3, secret_access_key: undefined };
        }
        const next: BlobStore = {
          ...old,
          ...(s3 ? { s3, location: `s3://${s3.bucket}${s3.prefix ? `/${s3.prefix.replace(/^\/+|\/+$/g, '')}` : ''}` } : {}),
          soft_quota_bytes: body.soft_quota_bytes ?? null,
          capacity_bytes: body.soft_quota_bytes ?? null,
        };
        state.blobStores = state.blobStores.map((b) => (b.name === old.name ? next : b));
        return HttpResponse.json(next);
      }, true),
    ),

    http.delete(
      api('/blob-stores/:name'),
      withGuard(({ params }) => {
        const s = state.blobStores.find((b) => b.name === params.name);
        if (!s) return error(404, { code: 'not_found', message: `blob store "${String(params.name)}" not found` });
        if (s.repository_count > 0 || s.blob_count > 0) {
          return error(409, { code: 'in_use', message: `blob store "${s.name}" is used by ${s.repository_count} repositories; move or delete them first` });
        }
        state.blobStores = state.blobStores.filter((b) => b.name !== s.name);
        return new HttpResponse(null, { status: 204 });
      }, true),
    ),

    http.post(
      api('/blob-stores'),
      withGuard(async ({ request }) => {
        const body = (await request.json()) as BlobStoreInput;
        if (!STORE_NAME.test(body.name ?? '')) return error(400, { code: 'invalid_argument', message: `blob store name "${body.name}" is invalid` });
        if (body.kind === 'fs' && !body.fs?.path?.startsWith('/')) return error(400, { code: 'invalid_argument', message: 'fs blob store needs an absolute fs.path' });
        if (body.kind === 's3' && !body.s3?.bucket) return error(400, { code: 'invalid_argument', message: 's3 blob store needs s3.bucket' });
        if (state.blobStores.some((b) => b.name === body.name)) return error(409, { code: 'conflict', message: `blob store "${body.name}" already exists` });
        const s3 = body.s3 ? { ...body.s3, secret_access_key: undefined } : undefined;
        const store: BlobStore = {
          id: `b_${Date.now()}`,
          name: body.name,
          kind: body.kind,
          ...(body.soft_quota_bytes ? { soft_quota_bytes: body.soft_quota_bytes } : {}),
          ...(body.fs ? { fs: body.fs } : {}),
          ...(s3 ? { s3 } : {}),
          state: 'unknown',
          location: body.kind === 'fs' ? body.fs!.path! : `s3://${body.s3!.bucket}/${body.s3!.prefix ?? ''}`,
          used_bytes: 0,
          capacity_bytes: body.soft_quota_bytes ?? null,
          repository_count: 0,
          blob_count: 0,
          reclaimable_bytes: 0,
          dedup_saved_bytes: 0,
          write_latency_ms: null,
          created_at: new Date().toISOString(),
        };
        state.blobStores = [...state.blobStores, store];
        return HttpResponse.json(store, { status: 201 });
      }, true),
    ),

    // ":test" is part of the last path segment. Buckets named no-such-* are
    // missing and access keys starting with WRONG are refused.
    http.post(
      new RegExp('/api/v1/blob-stores:test$'),
      withGuard(async ({ request }) => {
        const body = (await request.json()) as BlobStoreInput;
        if (body.kind !== 's3') return error(400, { code: 'invalid_argument', message: 'only s3 blob stores can be tested: invalid argument' });
        if (!body.s3?.bucket) return error(400, { code: 'invalid_argument', message: 's3 blob store needs s3.bucket: invalid argument' });
        const at = body.s3.endpoint || 'https://s3.amazonaws.com';
        const step = (name: string, message = 'ok') => ({ name, status: message === 'ok' ? 'ok' : 'failed', message, latency_ms: 4 });
        let steps;
        if (body.s3.bucket.startsWith('no-such')) steps = [step('bucket', `bucket "${body.s3.bucket}" not found at ${at} (NoSuchBucket)`)];
        else if (body.s3.access_key_id?.startsWith('WRONG')) {
          steps = [step('bucket', `bucket "${body.s3.bucket}" at ${at}: The Access Key Id you provided does not exist in our records. (InvalidAccessKeyId)`)];
        } else steps = ['bucket', 'write', 'read', 'delete'].map((n) => step(n));
        const failed = steps.find((x) => x.status === 'failed');
        return HttpResponse.json({ ok: !failed, message: failed ? failed.message : 'Connected: the bucket accepts writes, reads and deletes.', steps, latency_ms: 16 });
      }, true),
    ),

    // ":invalidate" is part of the last path segment.
    http.post(
      new RegExp('/api/v1/repositories/([^/]+)/cache:invalidate$'),
      withGuard(({ request }) => {
        const name = decodeURIComponent(/repositories\/([^/]+)\/cache:invalidate$/.exec(new URL(request.url).pathname)![1]!);
        const repo = repositories().find((r) => r.name === name && readableRepos().includes(r.name));
        if (!repo) return error(404, { code: 'not_found', message: `repository "${name}" not found` });
        if (repo.type !== 'proxy') {
          return error(400, { code: 'invalid_argument', message: `repository "${name}" is a ${repo.type} repository, not a proxy: invalid argument` });
        }
        return HttpResponse.json({ repository: name, negative_entries: 3, rate_limited_hosts: 0 });
      }, true),
    ),
  ];
}
