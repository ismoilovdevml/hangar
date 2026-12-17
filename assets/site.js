/* Hangar website: gentle scroll animations, tabs, copy. No dependencies. */
(function () {
  'use strict';
  var root = document.documentElement;
  root.classList.add('js');
  var reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };
  var clamp = function (v, a, b) { return Math.max(a, Math.min(b, v)); };

  /* copy */
  function copyText(text, btn) {
    var done = function () { btn.textContent = 'Copied'; setTimeout(function () { btn.textContent = 'Copy'; }, 1400); };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(text).then(done, function () { select(btn); });
    else select(btn);
  }
  function select(btn) {
    var el = btn.parentElement.querySelector('code, pre'); if (!el) return;
    var r = document.createRange(); r.selectNodeContents(el); var s = getSelection(); s.removeAllRanges(); s.addRange(r);
    btn.textContent = 'Press ⌘C';
  }
  $$('[data-copy]').forEach(function (b) { b.addEventListener('click', function () { copyText($(b.dataset.copy).textContent.trim(), b); }); });

  /* install tabs: click or arrow keys, one panel visible */
  var tabs = $$('.tabs [role="tab"]');
  function pick(t) {
    tabs.forEach(function (x) {
      var on = x === t;
      x.setAttribute('aria-selected', on ? 'true' : 'false');
      x.tabIndex = on ? 0 : -1;
      document.getElementById(x.getAttribute('aria-controls')).hidden = !on;
    });
  }
  tabs.forEach(function (t, i) {
    t.addEventListener('click', function () { pick(t); });
    t.addEventListener('keydown', function (e) {
      var d = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0;
      if (!d) return;
      e.preventDefault();
      var n = tabs[(i + d + tabs.length) % tabs.length];
      pick(n);
      n.focus();
    });
  });
  $$('.panels .copy').forEach(function (b) { b.addEventListener('click', function () { copyText(b.parentElement.querySelector('pre').textContent.trim(), b); }); });


  /* live demo: load the frame when it comes near, fit its 1440x900 page to the frame, mirror its address */
  var demoFrame = $('#app-frame'), view = $('#app-view'), pathEl = $('#app-path');
  if (demoFrame && view) {
    var wide = window.matchMedia('(min-width: 761px)');
    var fit = function () { view.style.setProperty('--k', (view.clientWidth / 1440).toFixed(4)); };
    var load = function () { if (!demoFrame.getAttribute('src') && wide.matches) demoFrame.src = demoFrame.dataset.src; };
    fit();
    addEventListener('resize', fit);
    // The demo is the whole web UI (over a megabyte): it loads when asked for.
    var loadBtn = $('#demo-load');
    var start = function (to) {
      if (!wide.matches) return false;
      if (loadBtn) loadBtn.hidden = true;
      if (to !== undefined) demoFrame.src = to; else load();
      return true;
    };
    if (loadBtn) loadBtn.addEventListener('click', function () { start(); demoFrame.focus(); });
    // The screenshot stays until the demo has drawn its first page.
    var poster = $('#app-poster');
    demoFrame.addEventListener('load', function () { if (poster && demoFrame.getAttribute('src')) poster.hidden = true; });
    if (wide.addEventListener) wide.addEventListener('change', fit);
    setInterval(function () {
      if (!demoFrame.getAttribute('src')) return;
      try { pathEl.textContent = demoFrame.contentWindow.location.pathname.replace(/^.*?\/demo\/?/, ''); } catch (e) { /* not loaded yet */ }
    }, 500);
  }



  /* demo tour: show a page of the demo in the frame */
  var tourBtns = $$('.tour [data-go]');
  tourBtns.forEach(function (b) {
    b.addEventListener('click', function () {
      if (!demoFrame) return;
      var to = 'demo/' + (b.dataset.go ? '#/' + b.dataset.go : '#/');
      if (!wideOk()) { window.open(to, '_blank', 'noopener'); return; }
      start(to);
      tourBtns.forEach(function (x) { x.setAttribute('aria-pressed', x === b ? 'true' : 'false'); });
    });
  });
  function wideOk() { return window.matchMedia('(min-width: 761px)').matches; }

  /* formats: show how a client connects */
  var SNIPPETS = {"ansible": {"label": "Ansible", "code": "# ansible.cfg\n[galaxy]\nserver_list = hangar\n[galaxy_server.hangar]\nurl = https://hangar.example.com/repository/ansible-group/\ntoken = <token>"}, "apk": {"label": "Alpine (apk)", "code": "# /etc/apk/repositories\nhttps://hangar.example.com/repository/alpine/v3.25/main\nhttps://hangar.example.com/repository/alpine/v3.25/community\napk add curl"}, "apt": {"label": "APT (Debian, Ubuntu)", "code": "deb [signed-by=/etc/apt/keyrings/hangar.gpg] \\\n  https://hangar.example.com/repository/apt-hosted/ stable main"}, "cargo": {"label": "Cargo", "code": "# .cargo/config.toml\n[registries.hangar]\nindex = \"sparse+https://hangar.example.com/repository/cargo-group/index/\"\n\ncargo add serde --registry hangar"}, "composer": {"label": "Composer (PHP)", "code": "composer config --global --auth http-basic.hangar.example.com ci \"$TOKEN\"\ncomposer config repositories.hangar composer https://hangar.example.com/repository/php\ncomposer require monolog/monolog"}, "conda": {"label": "Conda", "code": "conda config --add channels https://ci:$TOKEN@hangar.example.com/repository/conda-group\nconda install numpy pandas\n# pixi: [workspace] channels = [\"https://hangar.example.com/repository/conda-group\"]"}, "cran": {"label": "R (CRAN)", "code": "options(repos = c(CRAN = \"https://hangar.example.com/repository/cran/\"))\ninstall.packages(\"data.table\")\nremotes::install_version(\"R6\", \"2.5.0\")"}, "docker": {"label": "Docker / OCI", "code": "echo \"$TOKEN\" | docker login hangar.example.com -u ci --password-stdin\ndocker pull hangar.example.com/docker-group/library/nginx:1.29\ndocker push hangar.example.com/docker-hosted/team/api:1.4.0"}, "go": {"label": "Go modules", "code": "go env -w GOPROXY=https://hangar.example.com/repository/go-group\ngo env -w GOPRIVATE=git.example.com/acme\ngo get golang.org/x/text"}, "helm": {"label": "Helm (chart & OCI)", "code": "helm repo add hangar https://hangar.example.com/repository/helm-group/ \\\n  --username ci --password \"$TOKEN\"\nhelm install web hangar/web"}, "huggingface": {"label": "Hugging Face", "code": "export HF_ENDPOINT=https://hangar.example.com/repository/huggingface\nexport HF_TOKEN=\"$TOKEN\"\nhf download Qwen/Qwen3-0.6B"}, "maven": {"label": "Maven / Gradle", "code": "<!-- ~/.m2/settings.xml -->\n<mirror>\n  <id>hangar</id><mirrorOf>*</mirrorOf>\n  <url>https://hangar.example.com/repository/maven-group/</url>\n</mirror>"}, "mcp": {"label": "MCP registry", "code": "# the registry URL for GitHub Copilot and VS Code\nhttps://hangar.example.com/repository/mcp\n# publish with mcp-publisher (a Hangar token in its token file)\nprintf '{\"token\":\"%s\",\"method\":\"none\",\"registry\":\"%s\"}' \"$TOKEN\" https://hangar.example.com/repository/mcp > ~/.config/mcp-publisher/token.json\nmcp-publisher publish"}, "mlflow": {"label": "MLflow", "code": "mlflow server --no-serve-artifacts \\\n  --default-artifact-root https://hangar.example.com/repository/mlflow/api/2.0/mlflow-artifacts/artifacts\nexport MLFLOW_TRACKING_USERNAME=ci MLFLOW_TRACKING_PASSWORD=\"$TOKEN\""}, "npm": {"label": "npm", "code": "npm config set registry https://hangar.example.com/repository/npm-group/\nnpm config set //hangar.example.com/repository/npm-group/:_authToken \"$TOKEN\"\nnpm install react"}, "nuget": {"label": "NuGet", "code": "dotnet nuget add source https://hangar.example.com/repository/nuget-group/index.json \\\n  --name hangar --username ci --password \"$TOKEN\" --store-password-in-clear-text"}, "pypi": {"label": "PyPI", "code": "pip install requests \\\n  --index-url https://__token__:$TOKEN@hangar.example.com/repository/pypi-group/simple/"}, "raw": {"label": "Raw files", "code": "curl -u ci:\"$TOKEN\" --upload-file app-1.0.tar.gz \\\n  https://hangar.example.com/repository/raw-hosted/tools/1.0/app-1.0.tar.gz"}, "rpm": {"label": "RPM (RHEL, Rocky)", "code": "[hangar]\nname=Hangar\nbaseurl=https://hangar.example.com/repository/rpm-hosted/\ngpgcheck=1"}, "rubygems": {"label": "RubyGems", "code": "bundle config set --global https://hangar.example.com/repository/gems/ ci:$TOKEN\n# Gemfile\nsource \"https://hangar.example.com/repository/gems/\""}, "terraform": {"label": "Terraform / OpenTofu", "code": "provider_installation {\n  network_mirror {\n    url = \"https://hangar.example.com/repository/terraform/providers/\"\n  }\n}"}};
  var fmtBtns = $$('.fmt'), snipEl = $('#snippet-code');
  function showFmt(b) {
    if (!snipEl) return;
    fmtBtns.forEach(function (x) { x.setAttribute('aria-pressed', x === b ? 'true' : 'false'); });
    snipEl.textContent = SNIPPETS[b.dataset.fmt].code;
  }
  fmtBtns.forEach(function (b) { b.addEventListener('click', function () { showFmt(b); }); });
  if (fmtBtns.length) showFmt(fmtBtns[0]);


  /* scroll tour: the step in the middle of the screen picks the screenshot */
  var steps = $$('.step'), shotImgs = $$('.shot-frame img');
  if (steps.length && 'IntersectionObserver' in window) {
    var so = new IntersectionObserver(function (es) {
      es.forEach(function (e) {
        if (!e.isIntersecting) return;
        var i = e.target.dataset.step;
        steps.forEach(function (x) { x.classList.toggle('on', x.dataset.step === i); });
        shotImgs.forEach(function (x) { x.classList.toggle('on', x.dataset.step === i); });
      });
    }, { rootMargin: '-45% 0px -45% 0px' });
    steps.forEach(function (x) { so.observe(x); });
    steps[0].classList.add('on');
  } else steps.forEach(function (x) { x.classList.add('on'); });

  /* reveal below the fold */
  if ('IntersectionObserver' in window && !reduce) {
    var io = new IntersectionObserver(function (es) {
      es.forEach(function (e) {
        if (!e.isIntersecting) return;
        var el = e.target, i = Array.prototype.indexOf.call(el.parentElement.children, el);
        setTimeout(function () { el.classList.remove('pending'); }, Math.min(i, 4) * 90);
        io.unobserve(el);
      });
    }, { rootMargin: '0px 0px -10% 0px' });
    $$('.reveal').forEach(function (el) { if (el.getBoundingClientRect().top > innerHeight * 0.95) { el.classList.add('pending'); io.observe(el); } });
  }

  /* count-up numbers */
  if ('IntersectionObserver' in window && !reduce) {
    var co = new IntersectionObserver(function (es) {
      es.forEach(function (e) {
        if (!e.isIntersecting) return;
        var el = e.target, to = +el.dataset.count, t0 = performance.now();
        (function step(t) { var k = clamp((t - t0) / 900, 0, 1); el.textContent = Math.round(to * (1 - Math.pow(1 - k, 3))); if (k < 1) requestAnimationFrame(step); })(t0);
        co.unobserve(el);
      });
    }, { threshold: 0.6 });
    $$('[data-count]').forEach(function (el) { co.observe(el); });
  }

  /* scroll-linked: progress, nav border, screenshot tilt, flow lines */
  var nav = $('#nav'), shot = $('#app'), flow = $('#flow');
  var nodes = flow ? $$('.node', flow) : [];
  var ticking = false;
  function frame() {
    ticking = false;
    var vh = innerHeight, max = root.scrollHeight - vh;
    root.style.setProperty('--p', max > 0 ? (scrollY / max).toFixed(4) : 0);
    nav.classList.toggle('scrolled', scrollY > 8);
    if (reduce) { if (flow) { flow.style.setProperty('--fill', 1); flow.style.setProperty('--fill2', 1); } return; }
    if (shot) {
      var r = shot.getBoundingClientRect();
      var k = clamp((r.top - vh * 0.12) / (vh * 0.55), 0, 1);   // 1 = still below, 0 = in place
      shot.style.setProperty('--tilt', k.toFixed(3));
      root.style.setProperty('--sun', clamp(scrollY / (vh * 0.9), 0, 1).toFixed(3));
    }
    if (flow) {
      var f = flow.getBoundingClientRect();
      var t = clamp((vh * 0.85 - f.top) / (vh * 0.5), 0, 1);  // 0 → 1 while the diagram crosses the screen
      flow.style.setProperty('--fill', clamp(t * 2, 0, 1).toFixed(3));
      flow.style.setProperty('--fill2', clamp(t * 2 - 1, 0, 1).toFixed(3));
      nodes[0].classList.toggle('lit', t > 0.02 && t < 0.5);
      nodes[1].classList.toggle('lit', t >= 0.45);
      nodes[2].classList.toggle('lit', t >= 0.98);
    }
  }
  addEventListener('scroll', function () { if (!ticking) { ticking = true; requestAnimationFrame(frame); } }, { passive: true });
  addEventListener('resize', frame);
  frame();

  /* theme: light by default; the sun/moon button switches and remembers (shared with the docs) */
  (function () {
    var btn = document.getElementById('theme-btn'), root = document.documentElement;
    if (!btn) return;
    var show = function () {
      var dark = root.dataset.theme === 'dark';
      btn.setAttribute('aria-pressed', String(dark));
      btn.setAttribute('aria-label', dark ? 'Light theme' : 'Dark theme');
      btn.title = dark ? 'Light theme' : 'Dark theme';
    };
    show();
    btn.addEventListener('click', function () {
      var dark = root.dataset.theme !== 'dark';
      if (dark) root.dataset.theme = 'dark'; else delete root.dataset.theme;
      try { localStorage.setItem('hangar-theme', dark ? 'dark' : 'light'); } catch (e) { /* private mode */ }
      show();
    });
  })();
})();
