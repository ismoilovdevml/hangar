import { describe, expect, it } from 'vitest';
import { clientLines, clientSetup, installCommands } from './clientSnippets';

const text = (lines: { text: string; comment?: boolean }[]) => lines.map((l) => l.text);
const code = (lines: { text: string; comment?: boolean }[]) => lines.filter((l) => !l.comment).map((l) => l.text);

describe('client snippets follow the repository type', () => {
  it('Maven mirrors only to a proxy or group; a hosted repository is added by URL', () => {
    const group = clientSetup({ format: 'maven', repository: 'maven-all', url: 'https://hangar.example.com/repository/maven-all/', type: 'group' });
    expect(text(group.setup)).toContain('    <mirror><id>maven-all</id><mirrorOf>*</mirrorOf><url>https://hangar.example.com/repository/maven-all/</url></mirror>');
    expect(group.publish).toEqual([]);

    const hosted = clientSetup({ format: 'maven', repository: 'maven-releases', url: 'https://hangar.example.com/repository/maven-releases/', type: 'hosted', publishes: true });
    const xml = text(hosted.setup).join('\n');
    expect(xml).not.toContain('<mirror>');
    expect(xml).toContain('<repositories><repository><id>maven-releases</id><url>https://hangar.example.com/repository/maven-releases/</url></repository></repositories>');
    expect(xml).toContain('<activeProfiles><activeProfile>maven-releases</activeProfile></activeProfiles>');
    expect(text(hosted.publish).join('\n')).toContain('<repository><id>maven-releases</id><url>https://hangar.example.com/repository/maven-releases/</url></repository>');

    // An unknown type is never a mirror for everything.
    expect(text(clientSetup({ format: 'maven', repository: 'm', url: 'https://h/repository/m/' }).setup).join('\n')).not.toContain('<mirror>');
  });

  it('keeps the shell export out of the settings.xml block', () => {
    const s = clientSetup({ format: 'maven', repository: 'maven-all', url: 'https://h/repository/maven-all/', type: 'group' });
    expect(text(s.shell ?? [])).toEqual(['export HANGAR_TOKEN=<token>']);
    expect(code(s.setup)[0]).toBe('<settings>');
    // The single-block form keeps it, commented.
    expect(clientLines({ format: 'maven', repository: 'maven-all', url: 'https://h/repository/maven-all/', type: 'group' })[0]).toEqual({
      text: '# export HANGAR_TOKEN=<token>',
      comment: true,
    });
  });

  it('Go over plain http says what is needed instead of a netrc that is never sent', () => {
    const locked = clientSetup({ format: 'go', repository: 'go-proxy', url: 'http://localhost:8080/repository/go-proxy/', type: 'proxy' });
    const all = text(locked.setup).join('\n');
    expect(all).toContain('sends credentials over HTTPS only');
    expect(all).toContain('turn on anonymous read for go-proxy');
    expect(all).not.toContain('machine ');
    const open = clientSetup({ format: 'go', repository: 'go-proxy', url: 'http://localhost:8080/repository/go-proxy/', type: 'proxy', anonymousRead: true });
    expect(code(open.setup)[0]).toBe('go env -w GOPROXY=http://localhost:8080/repository/go-proxy,direct');
    expect(text(open.setup).join('\n')).not.toContain('HTTPS only');
    // Over https the netrc machine is host[:port], which the go command matches.
    const tls = clientSetup({ format: 'go', repository: 'go-proxy', url: 'https://hangar.example.com:8443/repository/go-proxy/' });
    expect(text(tls.setup)).toContain('machine hangar.example.com:8443 login token password <token>');
  });

  it('cargo never names a registry crates-io, which is its own source', () => {
    const s = clientSetup({ format: 'cargo', repository: 'crates-io', url: 'https://h/repository/crates-io/', type: 'proxy' });
    expect(text(s.setup)).toEqual(expect.arrayContaining(['[registries.hangar-crates-io]', 'replace-with = "hangar-crates-io"']));
    expect(installCommands({ format: 'cargo', url: 'https://h/repository/crates-io/', repository: 'crates-io' }, { name: 'itoa', version: '1.0.11' })[0]!.lines[0]!.text).toBe(
      'cargo add itoa@1.0.11 --registry hangar-crates-io',
    );
  });

  it('Terraform: a credentials block for the host, the network mirror for providers, module addresses with the repository', () => {
    const group = clientSetup({ format: 'terraform', repository: 'tf-all', url: 'https://hangar.example.com/repository/tf-all', type: 'group', token: 'hgr_x' });
    const setup = text(group.setup).join('\n');
    expect(setup).toContain('credentials "hangar.example.com" {\n  token = "hgr_x"\n}');
    expect(setup).toContain('    url = "https://hangar.example.com/repository/tf-all/providers/"');
    expect(setup).toContain('source = "hangar.example.com/tf-all__<namespace>/<name>/<system>"');
    expect(group.publish).toEqual([]);
    const hosted = clientSetup({ format: 'terraform', repository: 'tf', url: 'https://hangar.example.com/repository/tf/', type: 'hosted', publishes: true });
    expect(text(hosted.publish).join('\n')).toContain('https://hangar.example.com/repository/tf/v1/modules/<namespace>/<name>/<system>/<version>');

    const target = { format: 'terraform', url: 'https://hangar.example.com/repository/tf/', repository: 'tf' } as const;
    const [provider] = installCommands(target, { namespace: 'registry.acme.io/acme', name: 'widget', version: '1.2.0' });
    expect(code(provider!.lines)).toContain('    widget = { source = "registry.acme.io/acme/widget", version = "1.2.0" }');
    const [mod] = installCommands(target, { namespace: 'acme', name: 'vpc/aws', version: '3.0.0' });
    expect(code(mod!.lines)).toEqual(['module "vpc" {', '  source  = "hangar.example.com/tf__acme/vpc/aws"', '  version = "3.0.0"', '}']);
  });

  it('Ansible: ansible.cfg names the repository as a Galaxy server; a hosted one keeps Galaxy after it', () => {
    const group = clientSetup({ format: 'ansible', repository: 'ansible-all', url: 'https://h/repository/ansible-all', type: 'group', publishes: true });
    expect(text(group.setup)).toEqual([
      '# ansible.cfg in the project (or ~/.ansible.cfg)',
      '[galaxy]',
      'server_list = ansible_all',
      '[galaxy_server.ansible_all]',
      'url = https://h/repository/ansible-all/',
      'token = <token>',
      '# Or in the environment: ANSIBLE_GALAXY_SERVER_LIST=ansible_all, ANSIBLE_GALAXY_SERVER_ANSIBLE_ALL_URL, ANSIBLE_GALAXY_SERVER_ANSIBLE_ALL_TOKEN',
    ]);
    expect(text(group.publish)).toEqual([
      'ansible-galaxy collection build',
      'ansible-galaxy collection publish ./<namespace>-<name>-<version>.tar.gz --server ansible_all',
    ]);

    const hosted = clientSetup({ format: 'ansible', repository: 'ansible-hosted', url: 'https://h/repository/ansible-hosted/', type: 'hosted', token: 'hgr_x' });
    expect(code(hosted.setup)).toEqual(
      expect.arrayContaining(['server_list = ansible_hosted, release_galaxy', 'token = hgr_x', '[galaxy_server.release_galaxy]', 'url = https://galaxy.ansible.com/']),
    );
    expect(hosted.publish).toEqual([]);
    // Collections only: Hangar serves no legacy roles.
    expect(text(clientLines({ format: 'ansible', repository: 'galaxy-proxy', url: 'https://h/repository/galaxy-proxy/', type: 'proxy' })).join('\n')).not.toMatch(/role/);

    const install = installCommands({ format: 'ansible', url: 'https://h/repository/ansible-all/', repository: 'ansible-all' }, { namespace: 'acme', name: 'tools', version: '1.2.0' });
    expect(install.map((o) => o.id)).toEqual(['ansible-galaxy', 'requirements']);
    expect(install[0]!.lines[0]!.text).toBe('ansible-galaxy collection install acme.tools:==1.2.0');
    expect(code(install[1]!.lines)).toEqual(['collections:', '  - name: acme.tools', '    version: "==1.2.0"']);
  });

  it('opts in to plain http where clients require it', () => {
    const nuget = clientSetup({ format: 'nuget', repository: 'n', url: 'http://localhost:8080/repository/n/' });
    expect(text(nuget.setup).join('\n')).toContain('--allow-insecure-connections');
    expect(text(clientSetup({ format: 'nuget', repository: 'n', url: 'https://h/repository/n/' }).setup).join('\n')).not.toContain('insecure');

    const pip = clientSetup({ format: 'pypi', repository: 'p', url: 'http://pkg.internal:8080/repository/p/' });
    expect(text(pip.setup)).toContain('pip config set global.trusted-host pkg.internal');
    expect(text(clientSetup({ format: 'pypi', repository: 'p', url: 'http://127.0.0.1:8080/repository/p/' }).setup)).toHaveLength(1);

    const gradle = installCommands({ format: 'maven', url: 'http://localhost:8080/repository/m/' }, { namespace: 'g', name: 'a', version: '1' }).find((x) => x.id === 'gradle')!;
    expect(text(gradle.lines)).toContain('        isAllowInsecureProtocol = true');
  });

  it('install commands carry the signed-in user and the credentials they need', () => {
    const raw = installCommands({ format: 'raw', url: 'https://h/repository/raw/', username: 'admin' }, { namespace: 'app/1.0.0', name: 'a.txt', version: '' });
    expect(raw[0]!.lines[0]!.text).toBe('curl -u admin:<token> -fLO https://h/repository/raw/app/1.0.0/a.txt');
    const pip = installCommands({ format: 'pypi', url: 'https://h/repository/p/' }, { name: 'x', version: '1' });
    expect(pip[0]!.lines[0]!.text).toBe('pip install x==1 --index-url https://__token__:<token>@h/repository/p/simple/');
    const gradle = installCommands({ format: 'maven', url: 'https://h/repository/m/', username: 'ci' }, { namespace: 'g', name: 'a', version: '1' }).find((x) => x.id === 'gradle')!;
    expect(text(gradle.lines)).toContain('        credentials { username = "ci"; password = System.getenv("HANGAR_TOKEN") }');
  });

  it('AI models: ollama, docker model or oras by layout; Ollama needs the repository on its own host or port', () => {
    const port = { format: 'docker' as const, repository: 'ollama', url: 'hangar.example.com:5051', plainRegistry: true };
    const [ollama, oras] = installCommands(port, { namespace: 'library', name: 'qwen2.5', version: '0.5b', model: 'ollama' });
    expect(text(ollama!.lines)).toEqual(['ollama pull --insecure hangar.example.com:5051/library/qwen2.5:0.5b']);
    expect(text(oras!.lines)).toEqual(['oras pull --plain-http hangar.example.com:5051/library/qwen2.5:0.5b']);
    const path = { format: 'docker' as const, repository: 'ollama', url: 'hangar.example.com/ollama' };
    expect(text(installCommands(path, { namespace: 'library', name: 'qwen2.5', version: '0.5b', model: 'ollama' })[0]!.lines)[0]).toMatch(/own host or port/);
    const dmr = installCommands({ format: 'docker', repository: 'ai', url: 'hangar.example.com/ai' }, { namespace: 'ai', name: 'smollm2', version: '135M', model: 'docker' });
    expect(dmr.map((x) => x.id)).toEqual(['docker-model', 'oras']);
    expect(text(dmr[0]!.lines)).toEqual(['docker model pull hangar.example.com/ai/ai/smollm2:135M']);
    expect(installCommands(path, { name: 'app', version: '1' }).map((x) => x.id)).toEqual(['docker', 'podman']);
  });

  it('Hugging Face: HF_ENDPOINT and HF_TOKEN; hosted repositories take hf upload as it is (Xet or LFS)', () => {
    const hosted = clientSetup({ format: 'huggingface', repository: 'models', url: 'https://h/repository/models/', type: 'hosted', publishes: true });
    expect(text(hosted.setup)).toEqual(['export HF_ENDPOINT=https://h/repository/models', 'export HF_TOKEN="<token>"']);
    expect(text(hosted.publish)[0]).toMatch(/^hf upload /);
    expect(text(hosted.publish).join('\n')).not.toContain('HF_HUB_DISABLE_XET');
    expect(clientSetup({ format: 'huggingface', repository: 'hf', url: 'https://h/repository/hf/', type: 'proxy' }).publish).toEqual([]);
  });

  it('Hugging Face datasets are downloaded as datasets', () => {
    const t = { format: 'huggingface' as const, url: 'https://h/repository/hf/' };
    expect(text(installCommands(t, { namespace: 'acme', name: 'tickets', version: 'abc', kind: 'dataset' })[0]!.lines)[0]).toContain(
      'hf download acme/tickets --repo-type dataset --revision abc',
    );
    expect(text(installCommands(t, { namespace: 'acme', name: 'bot', version: 'abc', kind: 'model' })[0]!.lines)[0]).not.toContain('--repo-type');
  });

  it('Hugging Face models: vLLM and transformers through HF_ENDPOINT; datasets with load_dataset', () => {
    const t = { format: 'huggingface' as const, url: 'https://h/repository/hf/' };
    const model = installCommands(t, { namespace: 'acme', name: 'bot', version: 'abc', kind: 'model' });
    expect(model.map((m) => m.id)).toEqual(['cli', 'python', 'vllm', 'sglang', 'transformers']);
    expect(text(model[2]!.lines)[0]).toBe('HF_ENDPOINT=https://h/repository/hf HF_TOKEN="<token>" vllm serve acme/bot --revision abc');
    expect(text(model[3]!.lines)[0]).toBe('HF_ENDPOINT=https://h/repository/hf HF_TOKEN="<token>" python -m sglang.launch_server --model-path acme/bot --revision abc');
    // GGUF models run in llama.cpp, which sends only hf_-shaped tokens.
    const gguf = installCommands({ ...t, token: 'hgr_abc123' }, { namespace: 'acme', name: 'bot-GGUF', version: 'abc', kind: 'model', gguf: true });
    expect(gguf.map((m) => m.id)).toEqual(['cli', 'python', 'llama.cpp']);
    expect(text(gguf[2]!.lines)[1]).toBe('HF_ENDPOINT=https://h/repository/hf HF_TOKEN="hf_hgrabc123" llama-server -hf acme/bot-GGUF');
    expect(text(installCommands(t, { namespace: 'a', name: 'b', version: 'c', kind: 'model', gguf: true })[2]!.lines)[1]).toContain('HF_TOKEN="hf_hgr<token without hgr_>"');
    const ds = installCommands(t, { namespace: 'acme', name: 'tickets', version: 'abc', kind: 'dataset' });
    expect(ds.map((m) => m.id)).toEqual(['cli', 'python', 'datasets']);
  });

  it('MCP: the registry URL for clients, mcp-publisher through its token file', () => {
    const group = clientSetup({ format: 'mcp', repository: 'mcp', url: 'https://h/repository/mcp/', type: 'group', publishes: true });
    expect(text(group.setup)).toContain('https://h/repository/mcp');
    expect(text(group.setup)).toContain('curl -H "Authorization: Bearer <token>" "https://h/repository/mcp/v0.1/servers?version=latest"');
    expect(text(group.publish)[2]).toBe('mcp-publisher publish');
    expect(text(group.publish)[1]).toContain('"registry":"%s"}\' "<token>" "https://h/repository/mcp"');
    expect(clientSetup({ format: 'mcp', repository: 'mcp', url: 'https://h/repository/mcp/', type: 'proxy' }).publish).toEqual([]);
    const install = installCommands({ format: 'mcp', url: 'https://h/repository/mcp/' }, { namespace: 'io.github.acme', name: 'weather', version: '1.0.0' });
    expect(text(install[0]!.lines)).toEqual(['curl -H "Authorization: Bearer <token>" https://h/repository/mcp/v0.1/servers/io.github.acme%2Fweather/versions/1.0.0']);
  });

  it('Composer: a composer repository, auth.json credentials, uploads with curl', () => {
    const group = clientSetup({ format: 'composer', repository: 'php', url: 'https://h/repository/php/', type: 'group', publishes: true, username: 'ci' });
    expect(text(group.shell ?? [])).toEqual(['composer config --global --auth http-basic.h ci <token>']);
    expect(text(group.setup)).toContain('    { "packagist.org": false }');
    expect(text(group.publish)[2]).toBe('curl -fu ci:<token> --upload-file package.zip https://h/repository/php/packages/upload/<vendor>/<package>/<version>');
    const hosted = clientSetup({ format: 'composer', repository: 'php', url: 'http://localhost:8080/repository/php/', type: 'hosted' });
    expect(text(hosted.setup)).toContain('"config": { "secure-http": false },');
    expect(text(hosted.setup)).not.toContain('    { "packagist.org": false }');
    expect(text(installCommands({ format: 'composer', url: 'https://h/repository/php/' }, { namespace: 'acme', name: 'widget', version: '1.2.0' })[0]!.lines)).toEqual([
      'composer require acme/widget:1.2.0',
    ]);
  });

  it('RubyGems: Bundler credentials, gem push with GEM_HOST_API_KEY, gem install', () => {
    const s = clientSetup({ format: 'rubygems', repository: 'gems', url: 'https://h/repository/gems/', type: 'hosted', publishes: true, username: 'ci' });
    expect(text(s.shell ?? [])).toEqual(['bundle config set --global https://h/repository/gems/ ci:<token>']);
    expect(text(s.setup)).toContain('source "https://h/repository/gems/"');
    expect(text(s.publish)).toEqual(['export GEM_HOST_API_KEY=<token>', 'gem push --host https://h/repository/gems <name>-<version>.gem']);
    const [bundler, gem] = installCommands({ format: 'rubygems', url: 'https://h/repository/gems/' }, { name: 'nokogiri', version: '1.16.0-x86_64-linux' });
    expect(text(bundler!.lines)).toContain('gem "nokogiri", "1.16.0"');
    expect(text(gem!.lines)).toEqual(['gem install nokogiri -v 1.16.0 --platform x86_64-linux --source https://h/repository/gems/']);
  });

  it('Alpine: the hosted key under its signature name, repositories lines with credentials, curl uploads', () => {
    const s = clientSetup({ format: 'apk', repository: 'alpine-local', url: 'https://h/repository/alpine-local/', type: 'hosted', publishes: true, username: 'ci' });
    expect(text(s.setup)).toEqual([
      'wget -O /etc/apk/keys/hangar-h-alpine-local.rsa.pub https://ci:<token>@h/repository/alpine-local/keys/hangar-h-alpine-local.rsa.pub',
      'echo "https://ci:<token>@h/repository/alpine-local/v3.25/main" >> /etc/apk/repositories',
      'apk update',
    ]);
    expect(text(s.publish)).toEqual(['curl -u ci:<token> -T <name>-<version>-r<n>.apk https://h/repository/alpine-local/v3.25/main/<arch>/']);
    const proxy = clientSetup({ format: 'apk', repository: 'alpine', url: 'https://h/repository/alpine/', type: 'proxy', anonymousRead: true });
    expect(text(proxy.setup)).toContain('echo "https://h/repository/alpine/v3.25/community" >> /etc/apk/repositories');
    const [add] = installCommands({ format: 'apk', url: 'https://h/repository/alpine/' }, { name: 'curl', version: '8.17.0-r0' });
    expect(text(add!.lines)).toEqual(['apk add curl=8.17.0-r0']);
  });

  it('MLflow: the artifact root for the tracking server, credentials in the MLflow environment', () => {
    const s = clientSetup({ format: 'mlflow', repository: 'ml', url: 'https://h/repository/ml/', type: 'hosted', publishes: true, username: 'ci' });
    expect(text(s.shell ?? [])).toEqual(['export MLFLOW_TRACKING_USERNAME=ci', 'export MLFLOW_TRACKING_PASSWORD=<token>']);
    expect(text(s.setup)).toContain('mlflow server --backend-store-uri <database-uri> --default-artifact-root https://h/repository/ml/api/2.0/mlflow-artifacts/artifacts --no-serve-artifacts');
    expect(s.publish).toEqual([]);
    const [dl] = installCommands({ format: 'mlflow', url: 'https://h/repository/ml/' }, { namespace: '1', name: 'm-7f3a', version: '' });
    expect(text(dl!.lines)).toEqual(['mlflow artifacts download --artifact-uri https://h/repository/ml/api/2.0/mlflow-artifacts/artifacts/1/models/m-7f3a']);
  });

  it('CRAN: options(repos) with Basic credentials, curl uploads, remotes and renv installs', () => {
    const s = clientSetup({ format: 'cran', repository: 'r-local', url: 'https://h/repository/r-local/', type: 'hosted', publishes: true, username: 'ci' });
    expect(text(s.setup)).toContain('options(repos = c(hangar = "https://ci:<token>@h/repository/r-local"))');
    expect(text(s.publish)).toContain('curl -u ci:<token> -T <name>_<version>.tar.gz https://h/repository/r-local/src/contrib/');
    const open = clientSetup({ format: 'cran', repository: 'cran', url: 'https://h/repository/cran/', type: 'proxy', anonymousRead: true });
    expect(text(open.setup)).toContain('options(repos = c(hangar = "https://h/repository/cran"))');
    expect(open.publish).toEqual([]);
    const [r, renv] = installCommands({ format: 'cran', url: 'https://h/repository/cran/' }, { name: 'data.table', version: '1.16.4' });
    expect(text(r!.lines)).toEqual(['remotes::install_version("data.table", version = "1.16.4", repos = "https://h/repository/cran")']);
    expect(text(renv!.lines)).toEqual(['renv::install("data.table@1.16.4")']);
  });

  it('Conda: a channel with Basic credentials, pixi auth, curl and rattler-build uploads', () => {
    const s = clientSetup({ format: 'conda', repository: 'conda-local', url: 'https://h/repository/conda-local/', type: 'hosted', publishes: true, username: 'ci' });
    expect(text(s.setup)).toContain('conda config --add channels https://ci:<token>@h/repository/conda-local/');
    expect(text(s.setup)).toContain('pixi auth login h --username ci --password <token>');
    expect(text(s.publish)).toContain('rattler-build upload artifactory --url https://h/repository/ --channel conda-local --username ci --password <token> <package>.conda');
    const open = clientSetup({ format: 'conda', repository: 'forge', url: 'https://h/repository/forge/', type: 'proxy', anonymousRead: true });
    expect(text(open.setup)).toContain('conda config --add channels https://h/repository/forge/');
    expect(open.publish).toEqual([]);
    const [condaCmd, pixi] = installCommands({ format: 'conda', url: 'https://h/repository/forge' }, { name: 'pyarrow', version: '18.1.0' });
    expect(text(condaCmd!.lines)).toEqual(['conda install -c https://h/repository/forge/ pyarrow=18.1.0']);
    expect(text(pixi!.lines)).toEqual(['pixi add pyarrow==18.1.0']);
  });
});

describe('Scala and Spark commands for a Maven artifact', () => {
  const url = 'https://hangar.example.com/repository/maven-all/';
  const byId = (name: string) =>
    Object.fromEntries(installCommands({ format: 'maven', url }, { namespace: 'com.acme', name, version: '1.4.0' }).map((c) => [c.id, c.lines.map((x) => x.text).join('\n')]));

  it('writes a cross-built Scala artifact with %% and plain ones with %', () => {
    const scala = byId('etl_2.13');
    expect(scala.sbt).toContain('libraryDependencies += "com.acme" %% "etl" % "1.4.0"');
    expect(scala.sbt).toContain('credentials += Credentials("Hangar", "hangar.example.com", ');
    expect(scala.sbt).toContain(`resolvers += "hangar" at "${url}"`);
    expect(byId('etl')['sbt']).toContain('"com.acme" % "etl" % "1.4.0"');
    expect(byId('spark-sql_3')['sbt']).toContain('%% "spark-sql"');
  });

  it('gives Coursier and spark-submit the repository and coordinates', () => {
    const c = byId('etl_2.12');
    expect(c.coursier).toContain(`cs fetch com.acme:etl_2.12:1.4.0 -r ${url}`);
    expect(c.coursier).toContain('COURSIER_CREDENTIALS="hangar.example.com ');
    expect(c.spark).toContain('--packages com.acme:etl_2.12:1.4.0');
    expect(c.spark).toContain('--repositories https://');
  });

  it('gives Mill 1.x the repository and the dependency, :: for a Scala artifact', () => {
    expect(byId('etl_2.13').mill).toContain(`def repositories = Seq("${url}")`);
    expect(byId('etl_2.13').mill).toContain('def mvnDeps = Seq(mvn"com.acme::etl:1.4.0")');
    expect(byId('etl').mill).toContain('mvn"com.acme:etl:1.4.0"');
  });
});
