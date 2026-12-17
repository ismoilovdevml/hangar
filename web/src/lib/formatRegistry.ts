import type { Format, RepositoryType } from '../api/types';
import type { Tone } from './format';

/**
 * What the web UI knows about each package format, in one place: adding a
 * format means one entry here (plus its mark in FormatIcon and its client
 * commands in clientSnippets). The per-field tables the screens import
 * (FORMAT_META, FORMAT_HINT, DEFAULT_REMOTE, ...) are derived from it.
 */
export interface FormatInfo {
  /** Display name. */
  label: string;
  /** Short code for pills and charts. */
  code: string;
  tone: Tone;
  /** Colour of the format in charts (a --fmt-* token). */
  bar: string;
  /** One-line hint under the format in the repository picker. */
  hint: string;
  /** Public upstream a new proxy starts from ('' = none suggested). */
  remote: string;
  /** Example routing pattern, the routing editor's placeholder. */
  routingExample: string;
  /** Repository types the format offers (default: hosted, proxy, group). */
  types?: RepositoryType[];
  /** Its clients can publish through a group (forwarded to one hosted member). */
  groupWrite?: boolean;
  /** Its proxies take related hosts (the files live on other hosts). */
  relatedHosts?: boolean;
  /** Well-known upstreams offered under a new proxy's remote URL. */
  presets?: { label: string; url: string }[];
}

/** Upstreams the data and JVM ecosystems proxy most (Kafka, Spark, Flink, Airflow...). */
const MAVEN_PRESETS = [
  { label: 'Maven Central', url: 'https://repo1.maven.org/maven2/' },
  { label: 'Confluent', url: 'https://packages.confluent.io/maven/' },
  { label: 'Apache releases', url: 'https://repository.apache.org/content/repositories/releases/' },
  { label: 'Apache snapshots', url: 'https://repository.apache.org/content/repositories/snapshots/' },
  { label: 'Spark Packages', url: 'https://repos.spark-packages.org/' },
  { label: 'Cloudera', url: 'https://repository.cloudera.com/artifactory/cloudera-repos/' },
  { label: 'OSGeo (GeoTools)', url: 'https://repo.osgeo.org/repository/release/' },
  { label: 'Gradle plugins', url: 'https://plugins.gradle.org/m2/' },
  { label: 'JitPack', url: 'https://jitpack.io/' },
];
const HELM_PRESETS = [
  { label: 'Apache Airflow', url: 'https://airflow.apache.org/' },
  { label: 'Strimzi (Kafka)', url: 'https://strimzi.io/charts/' },
  { label: 'Spark operator', url: 'https://kubeflow.github.io/spark-operator/' },
  { label: 'Trino', url: 'https://trinodb.github.io/charts/' },
];
const CRAN_PRESETS = [
  { label: 'CRAN', url: 'https://cloud.r-project.org/' },
  { label: 'Posit Package Manager', url: 'https://packagemanager.posit.co/cran/latest/' },
  { label: 'Bioconductor', url: 'https://bioconductor.org/packages/release/bioc/' },
];

const CONDA_PRESETS = [
  { label: 'conda-forge', url: 'https://conda.anaconda.org/conda-forge/' },
  { label: 'bioconda', url: 'https://conda.anaconda.org/bioconda/' },
  { label: 'PyTorch', url: 'https://conda.anaconda.org/pytorch/' },
  { label: 'NVIDIA', url: 'https://conda.anaconda.org/nvidia/' },
];
const DOCKER_PRESETS = [
  { label: 'Docker Hub', url: 'https://registry-1.docker.io' },
  { label: 'GitHub', url: 'https://ghcr.io' },
  { label: 'Quay', url: 'https://quay.io' },
  { label: 'Kubernetes', url: 'https://registry.k8s.io' },
];

export const FORMATS: Record<Format, FormatInfo> = {
  docker: { label: 'Docker', code: 'OCI', tone: 'info', bar: 'var(--fmt-docker)', hint: 'OCI images', remote: 'https://registry-1.docker.io', routingExample: 'team/*', groupWrite: true, presets: DOCKER_PRESETS },
  npm: { label: 'npm', code: 'NPM', tone: 'peach', bar: 'var(--fmt-npm)', hint: 'JavaScript', remote: 'https://registry.npmjs.org', routingExample: '@contoso/*', groupWrite: true },
  maven: { label: 'Maven', code: 'MVN', tone: 'violet', bar: 'var(--fmt-maven)', hint: 'Java, Scala, Kotlin', remote: 'https://repo1.maven.org/maven2/', routingExample: 'com.northwind', groupWrite: true, presets: MAVEN_PRESETS },
  pypi: { label: 'PyPI', code: 'PY', tone: 'sage', bar: 'var(--fmt-pypi)', hint: 'Python', remote: 'https://pypi.org', groupWrite: true, routingExample: 'northwind-*' },
  go: { label: 'Go', code: 'GO', tone: 'info', bar: 'var(--fmt-go)', hint: 'Go modules', remote: 'https://proxy.golang.org', groupWrite: true, routingExample: 'git.example.com/corp' },
  helm: { label: 'Helm', code: 'HELM', tone: 'info', bar: 'var(--fmt-helm)', hint: 'Charts', remote: '', groupWrite: true, routingExample: 'northwind-*', relatedHosts: true, presets: HELM_PRESETS },
  nuget: { label: 'NuGet', code: 'NUGET', tone: 'violet', bar: 'var(--fmt-nuget)', hint: '.NET', remote: 'https://api.nuget.org', groupWrite: true, routingExample: 'Northwind.*' },
  cargo: { label: 'Cargo', code: 'CRATE', tone: 'peach', bar: 'var(--fmt-cargo)', hint: 'Rust', remote: 'https://index.crates.io', routingExample: 'northwind-*', groupWrite: true },
  composer: { label: 'Composer', code: 'PHP', tone: 'peach', bar: 'var(--fmt-composer)', hint: 'PHP', remote: 'https://repo.packagist.org', routingExample: 'northwind/*', groupWrite: true, relatedHosts: true },
  rubygems: { label: 'RubyGems', code: 'GEM', tone: 'peach', bar: 'var(--fmt-rubygems)', hint: 'Ruby', remote: 'https://rubygems.org', routingExample: 'northwind-*', groupWrite: true, relatedHosts: true },
  conda: { label: 'Conda', code: 'CONDA', tone: 'sage', bar: 'var(--fmt-conda)', hint: 'conda, mamba, pixi', remote: 'https://conda.anaconda.org/conda-forge/', routingExample: 'northwind-*', types: ['hosted', 'proxy'], presets: CONDA_PRESETS },
  cran: { label: 'CRAN', code: 'R', tone: 'info', bar: 'var(--fmt-cran)', hint: 'R packages', remote: 'https://cloud.r-project.org/', routingExample: 'northwind*', types: ['hosted', 'proxy'], presets: CRAN_PRESETS },
  ansible: { label: 'Ansible', code: 'ANSIBLE', tone: 'neutral', bar: 'var(--fmt-ansible)', hint: 'Collections', remote: 'https://galaxy.ansible.com/api/', routingExample: 'northwind.*', groupWrite: true },
  terraform: { label: 'Terraform', code: 'TF', tone: 'violet', bar: 'var(--fmt-terraform)', hint: 'Providers, modules', remote: 'https://registry.terraform.io', routingExample: 'registry.acme.io/*' },
  huggingface: { label: 'Hugging Face', code: 'HF', tone: 'peach', bar: 'var(--fmt-huggingface)', hint: 'Models, datasets', remote: 'https://huggingface.co', routingExample: 'northwind/*', types: ['hosted', 'proxy'] },
  mcp: { label: 'MCP', code: 'MCP', tone: 'neutral', bar: 'var(--fmt-mcp)', hint: 'MCP servers', remote: 'https://registry.modelcontextprotocol.io', routingExample: 'io.github.modelcontextprotocol/*', groupWrite: true },
  mlflow: { label: 'MLflow', code: 'MLF', tone: 'info', bar: 'var(--fmt-mlflow)', hint: 'Model artifacts', remote: '', routingExample: '', types: ['hosted'] },
  apk: { label: 'Alpine', code: 'APK', tone: 'info', bar: 'var(--fmt-apk)', hint: 'Alpine packages', remote: 'https://cdn.alpinelinux.org/', routingExample: 'py3-*', types: ['hosted', 'proxy'] },
  apt: { label: 'APT', code: 'APT', tone: 'neutral', bar: 'var(--fmt-apt)', hint: 'Debian, Ubuntu', remote: 'http://deb.debian.org/debian', groupWrite: true, routingExample: 'northwind-*' },
  rpm: { label: 'RPM', code: 'RPM', tone: 'neutral', bar: 'var(--fmt-rpm)', hint: 'RHEL, Rocky, Fedora', remote: 'https://dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os/', groupWrite: true, routingExample: 'northwind-*' },
  raw: { label: 'Raw', code: 'RAW', tone: 'neutral', bar: 'var(--fmt-raw)', hint: 'Any file', remote: '', routingExample: 'internal/*' },
};

/** Every format, in the order the pickers list them. */
export const ALL_FORMATS = Object.keys(FORMATS) as Format[];

/** One field of every format, as a table by format. */
export function formatTable<K extends keyof FormatInfo>(key: K): Record<Format, FormatInfo[K]> {
  return Object.fromEntries(ALL_FORMATS.map((f) => [f, FORMATS[f][key]])) as Record<Format, FormatInfo[K]>;
}

/** The formats for which flag is set. */
export const formatsWith = (flag: 'groupWrite' | 'relatedHosts'): Format[] => ALL_FORMATS.filter((f) => FORMATS[f][flag]);
