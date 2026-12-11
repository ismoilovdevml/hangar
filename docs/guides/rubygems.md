# RubyGems

Hangar serves gem repositories for Ruby: your own gems in a hosted
repository, rubygems.org through a proxy that caches every gem, and both
behind one group URL. It speaks the compact index (`versions`,
`info/<gem>`, `names`), which Bundler and RubyGems 4 use, and the
`gem push` and `gem yank` API.

Placeholders:

- `hangar.example.com`: the host of `server.base_url`.
- `<user>`, `<token>`: your user name and a personal access token
  (`hgr_...`); pushes need write access, yanks delete access.

URLs of a repository `<repo>`:

| Purpose | URL |
|---|---|
| Gem source (Gemfile `source`, `gem --source`) | `https://hangar.example.com/repository/<repo>/` |
| Push host (`gem push --host`, `gem yank --host`) | `https://hangar.example.com/repository/<repo>` |

## Repositories

```bash
H=https://hangar.example.com
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "gems-hosted", "format": "rubygems", "type": "hosted"}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "rubygems-org", "format": "rubygems", "type": "proxy",
       "config": {"proxy": {"remote_url": "https://rubygems.org"}}}'
curl -X POST $H/api/v1/repositories -H "Authorization: Bearer $HANGAR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "gems", "format": "rubygems", "type": "group",
       "config": {"group": {"members": ["gems-hosted", "rubygems-org"], "write_member": "gems-hosted"}}}'
```

- **Hosted** holds your gems. A pushed version is not replaced by other
  bytes (write policy `allow_once`, the default). Platform gems
  (`nokogiri-1.18.0-x86_64-linux`) are versions of their own.
- **Proxy** stands in for rubygems.org (or another compact index
  server). Index files are fetched when a client asks and trusted for the
  repository's `metadata_ttl`; while the remote cannot be reached the
  last copy is served. A gem is downloaded once, checked against the
  sha256 its info file lists, and kept.
- **Group** merges its members' indexes; when two members have the same
  version, the first one's wins. Pushes and yanks through the group go to
  its write member.

## Bundler

In the Gemfile, the group as the only source:

```ruby
source "https://hangar.example.com/repository/gems/"
gem "rails", "~> 8.0"
gem "acme-widget", "~> 1.2"
```

Credentials go to Bundler's config, not to the Gemfile:

```bash
bundle config set --global https://hangar.example.com/repository/gems/ <user>:<token>
```

or, in CI, `BUNDLE_HANGAR__EXAMPLE__COM=<user>:<token>` (the host with
dots as `__`). Then `bundle install` and `bundle update` work as with
rubygems.org.

## gem

```bash
gem install acme-widget -v 1.2.0 --clear-sources \
  --source https://<user>:<token>@hangar.example.com/repository/gems/
```

gem install reads the gem's quick gemspec (`quick/Marshal.4.8/...`) for
each gem it installs: a hosted repository makes it from the gem's own
metadata, a proxy passes its remote's through, and a group answers from
its first member that has the gem.

## Publish a gem

```bash
gem build acme-widget.gemspec
export GEM_HOST_API_KEY=<token>
gem push --host https://hangar.example.com/repository/gems acme-widget-1.2.0.gem
gem yank acme-widget -v 1.2.0 --host https://hangar.example.com/repository/gems
```

`gem push` sends the key as is; Hangar takes the token, or `user:token`.
The gem's name, version, platform, dependencies, required Ruby and
RubyGems versions and checksum are what the index lists.

## Governance

- [License policies](license-policy.md) read the licenses of the
  gemspec, for pushed and for proxied gems.
- [Routing rules](routing-rules.md) keep your gem names off the
  rubygems.org proxy: a rule `acme-*` on the proxy member stops dependency
  confusion. A gem file is matched by the gem's own name
  (`foo-2fa-1.0.0.gem` is a version of `foo-2fa`).
- Quarantined versions are left out of the index and their files are
  refused.

## Limits

- No dependency API (`/api/v1/dependencies`) and no full Marshal index
  (`specs.4.8.gz`) of hosted gems: clients that need them (Bundler 1, old
  RubyGems) cannot install hosted gems. Proxies pass the remote's through.
- `gem owner` and signed gems (`gem cert`) are not supported.
