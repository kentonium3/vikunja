#!/usr/bin/env python3
"""Validate preview release evidence and publish its unchanged OCI manifest."""

import argparse
import base64
import datetime
import gzip
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.error
import urllib.parse
import urllib.request

IMAGE = 'kentonium3/vikunja'
REPO = 'repos/' + IMAGE
CHECKSET = '2fbd249ccb3adafb940419912d8838f63b506ebd6a74c0a24f5b3210c44a8538'
MANIFEST = 'application/vnd.oci.image.manifest.v1+json'
INDEX = 'application/vnd.oci.image.index.v1+json'
DOCKER_MANIFEST = 'application/vnd.docker.distribution.manifest.v2+json'
DOCKER_INDEX = 'application/vnd.docker.distribution.manifest.list.v2+json'
MANIFESTS = (MANIFEST, DOCKER_MANIFEST)
INDEXES = (INDEX, DOCKER_INDEX)
DIGEST = re.compile(r'sha256:[0-9a-f]{64}\Z')
HEX = re.compile(r'[0-9a-f]{64}\Z')
# Release tags of the RRULE preview line on any upstream v2 base, such as v2.8.0-rrule.12 or v2.9.1-rrule.13.
TAG = re.compile(r'v2\.[0-9]+\.[0-9]+-rrule\.[0-9]+\Z')
TARGET = 'app/vikunja/vikunja'


class CheckFailed(Exception):
    def __init__(self, message, stderr=''):
        super().__init__(message)
        self.stderr = stderr


class Unavailable(CheckFailed):
    pass


class UsageError(Exception):
    pass


def equal(field, actual, expected):
    if type(actual) is not type(expected) or actual != expected:
        raise CheckFailed(f'{field}: got {actual!r}, expected {expected!r}')


def require(condition, field):
    if not condition:
        raise CheckFailed(f'{field}: got invalid or missing value, expected valid evidence')


def sha(data):
    return hashlib.sha256(data).hexdigest()


def file_sha(path):
    with open(path, 'rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def read_json(path):
    return json.loads(Path(path).read_bytes())


def write_json(path, value):
    Path(path).write_text(json.dumps(value, sort_keys=True, indent=2) + '\n')


def safe_name(name):
    parts = PurePosixPath(name).parts
    require(name and '\x00' not in name and '\\' not in name
            and not name.startswith('/') and '..' not in parts, 'archive path')
    return str(PurePosixPath(name))


class Archive:
    """Read regular members only; never extract untrusted paths to disk."""

    def __init__(self, path):
        self.files = {}
        with tarfile.open(path, 'r:*') as archive:
            for member in archive:
                name = safe_name(member.name)
                if member.isdir():
                    continue
                require(member.isfile(), 'archive member type')
                require(name not in self.files, 'duplicate archive member')
                self.files[name] = archive.extractfile(member).read()
        equal('OCI layout', json.loads(self.files['oci-layout']), {'imageLayoutVersion': '1.0.0'})
        index_bytes = self.files['index.json']
        root = json.loads(index_bytes)
        equal('OCI index schemaVersion', root['schemaVersion'], 2)
        self.blobs = {}
        candidates = []
        self.index_digest = None

        def visit(desc, depth=0, top_digest=None):
            require(depth < 16, 'index nesting')
            top_digest = top_digest or desc['digest']
            data = self.blob(desc)
            media = desc['mediaType']
            obj = json.loads(data)
            if media in INDEXES:
                for child in obj['manifests']:
                    visit(child, depth + 1, top_digest)
            elif media in MANIFESTS:
                config = json.loads(self.blob(obj['config']))
                for layer in obj['layers']:
                    self.blob(layer)
                platform = desc.get('platform', config)
                attestation = desc.get('annotations', {}).get('vnd.docker.reference.type')
                if not attestation and platform.get('os') == 'linux' and platform.get('architecture') == 'amd64':
                    candidates.append((desc, obj, config, top_digest))
            else:
                raise CheckFailed('unsupported manifest media type')

        for desc in root['manifests']:
            visit(desc)
        equal('runtime manifest count', len(candidates), 1)
        self.descriptor, self.manifest, config, self.index_digest = candidates[0]
        equal('config platform', config['os'] + '/' + config['architecture'], 'linux/amd64')
        layers = self.manifest['layers']
        diffids = config['rootfs']['diff_ids']
        equal('DiffID count', len(diffids), len(layers))
        executable = None
        parents = {'app', 'app/vikunja'}
        for layer, diffid in zip(layers, diffids):
            raw = self.blob(layer)
            media = layer['mediaType']
            if media in ('application/vnd.oci.image.layer.v1.tar+gzip', 'application/vnd.docker.image.rootfs.diff.tar.gzip'):
                raw = gzip.decompress(raw)
            else:
                require(media in ('application/vnd.oci.image.layer.v1.tar', 'application/vnd.docker.image.rootfs.diff.tar'), 'layer media type')
            equal('layer DiffID', 'sha256:' + sha(raw), diffid)
            seen = False
            with tarfile.open(fileobj=io.BytesIO(raw), mode='r:') as contents:
                for member in contents:
                    name = safe_name(member.name)
                    p = PurePosixPath(name)
                    if p.name.startswith('.wh.'):
                        removed = str(p.parent / p.name[4:])
                        opaque = p.name == '.wh..wh..opq' and str(p.parent) in parents | {'.'}
                        require(not (executable is not None and (removed in parents | {TARGET} or opaque)), 'executable whiteout')
                    if name in parents:
                        require(member.isdir(), 'executable parent type')
                    if name == TARGET:
                        require(not seen, 'duplicate executable member')
                        require(member.isfile(), 'executable member type')
                        seen = True
                        executable = contents.extractfile(member).read()
        require(executable is not None, 'embedded executable')
        self.executable = executable
        cfg = config['config']
        self.identity = {
            'platform_manifest_digest': self.descriptor['digest'],
            'platform_manifest_media_type': self.descriptor['mediaType'],
            'config_digest': self.manifest['config']['digest'],
            'diff_ids': diffids,
            'layers': [{'digest': d['digest'], 'size': d['size'], 'media_type': d['mediaType']} for d in layers],
            'platform': 'linux/amd64', 'user': cfg['User'], 'entrypoint': cfg['Entrypoint'],
            'labels': cfg.get('Labels', {}),
            'archive_index_digest': self.index_digest,
        }
        equal('image user', self.identity['user'], '1000')
        equal('image entrypoint', self.identity['entrypoint'], ['/' + TARGET])
        if 'manifest.json' in self.files:
            legacy = json.loads(self.files['manifest.json'])
            equal('legacy manifest count', len(legacy), 1)
            equal('legacy config', 'sha256:' + sha(self.files[safe_name(legacy[0]['Config'])]), self.identity['config_digest'])
            equal('legacy layers', ['sha256:' + sha(self.files[safe_name(p)]) for p in legacy[0]['Layers']],
                  [d['digest'] for d in layers])

    def blob(self, desc):
        digest = desc['digest']
        require(isinstance(digest, str) and DIGEST.fullmatch(digest), 'blob digest syntax')
        data = self.files['blobs/sha256/' + digest[7:]]
        equal('blob digest', 'sha256:' + sha(data), digest)
        equal('blob size', len(data), desc['size'])
        self.blobs[digest] = data
        return data

    def layout(self, path):
        path = Path(path)
        path.mkdir()
        write_json(path / 'oci-layout', {'imageLayoutVersion': '1.0.0'})
        write_json(path / 'index.json', {'schemaVersion': 2, 'manifests': [self.descriptor]})
        cache = path.parent / 'verified-blobs'
        cache.mkdir(exist_ok=True)
        dest = path / 'blobs/sha256'
        dest.mkdir(parents=True)
        # Only the runtime manifest, its config and its layers are published.
        descriptors = [self.descriptor, self.manifest['config'], *self.manifest['layers']]
        for d in descriptors:
            target = dest / d['digest'][7:]
            if not target.exists():
                source = cache / d['digest'][7:]
                source.write_bytes(self.blob(d))
                try:
                    os.link(source, target)
                except OSError:
                    shutil.copyfile(source, target)
            equal('push blob digest', 'sha256:' + file_sha(target), d['digest'])
            equal('push blob size', target.stat().st_size, d['size'])


def required_assets(tag):
    return [f'vikunja-{tag}-linux-amd64-full.zip', f'vikunja-{tag}-docker-linux-amd64.tar.gz',
            'provenance.json', 'SHA256SUMS', 'image-qualification.json',
            'image-qualification.SHA256SUMS', 'ring3a-report.json', 'startup-check.json']


def gh_api(path, output=None):
    args = ['gh', 'api']
    if output is not None:
        args += ['-H', 'Accept: application/octet-stream']
    args.append(path)
    if output is None:
        result = subprocess.run(args, capture_output=True, check=False)
        require(result.returncode == 0, 'GitHub API request')
        return json.loads(result.stdout)
    with open(output, 'wb') as stream:
        result = subprocess.run(args, stdout=stream, stderr=subprocess.PIPE, check=False)
    require(result.returncode == 0, 'GitHub asset download')


def checksums(path, names, assets):
    entries = {}
    for line in Path(path).read_text().splitlines():
        match = re.fullmatch(r'([0-9a-f]{64}) [ *]([^\s]+)', line)
        require(match is not None, 'checksum line')
        digest, name = match.groups()
        require('/' not in name and '\\' not in name and '..' not in name and name in names, 'checksum bare name')
        require(name not in entries, 'duplicate checksum entry')
        entries[name] = digest
    equal('checksum membership', sorted(entries), sorted(names))
    for name, digest in entries.items():
        equal('checksum ' + name, file_sha(assets / name), digest)


def validate_record(q, provenance, report, startup, assets, tag, commit, archive):
    equal('qualification schema', q['schema'], 'rrule-image-qualification/1')
    equal('qualification tag', q['tag'], tag)
    require(q['created_at'] and q['tool']['path'] and q['tool']['commit'], 'qualification metadata')
    equal('qualification tool clean', q['tool']['clean'], True)
    equal('provenance schema', provenance['schema'], 'i5-preview-provenance/1')
    equal('provenance version', provenance['version'], tag)
    equal('provenance platform', provenance['platform'], 'linux/amd64')
    equal('source commit', commit, provenance['source']['commit'])
    equal('qualification source commit', q['source_commit'], commit)
    equal('archive identity', q['identity'], archive.identity)
    provenance_entrypoint = provenance['image']['entrypoint']
    if isinstance(provenance_entrypoint, str):
        provenance_entrypoint = [provenance_entrypoint]
    require(isinstance(provenance_entrypoint, list), 'provenance image.entrypoint must be a string or list')
    for field, pfield in [('platform_manifest_digest', 'platform_manifest'), ('config_digest', 'config_digest'),
                          ('platform', 'platform'), ('user', 'user')]:
        equal('provenance image.' + pfield, q['identity'][field], provenance['image'][pfield])
    equal('provenance image.entrypoint', q['identity']['entrypoint'], provenance_entrypoint)
    names = required_assets(tag)
    for field, name in zip(('zip', 'archive', 'provenance'), names):
        equal('release_assets.' + field + '.name', q['release_assets'][field]['name'], name)
        equal('release_assets.' + field + '.sha256', q['release_assets'][field]['sha256'], file_sha(assets / name))
    exe = q['executable']
    equal('executable path', exe['path_in_image'], '/' + TARGET)
    equal('executable sha256', exe['sha256'], sha(archive.executable))
    equal('executable size', exe['size_bytes'], len(archive.executable))
    equal('embedded executable', exe['sha256'], provenance['image']['embedded_binary_sha256'])
    if q['mode'] == 'extracted-executable':
        equal('extracted-executable release', tag, 'v2.8.0-rrule.5')
        equal('check-set pin', q['ring3a']['checkset_digest'], CHECKSET)
        equal('executable expected_from', exe['expected_from'], 'provenance.image.embedded_binary_sha256')
    else:
        equal('qualification mode', q['mode'], 'zip-executable')
        equal('ZIP executable', exe['sha256'], provenance['executable_sha256'])
        equal('embedded equals ZIP', provenance['image']['embedded_binary_equals_zip_executable'], True)
        equal('revision label', q['identity']['labels']['org.opencontainers.image.revision'], commit)
        equal('executable expected_from', exe['expected_from'], 'provenance.executable_sha256')
        equal('Ring 3a ZIP', report['binary']['zip_sha256'], q['release_assets']['zip']['sha256'])
    equal('Ring 3a hash', q['ring3a']['report_sha256'], file_sha(assets / 'ring3a-report.json'))
    equal('startup hash', q['startup_check']['result_sha256'], file_sha(assets / 'startup-check.json'))
    equal('Ring 3a verdict', report['verdict'], 'green')
    equal('Ring 3a deploy_eligible', report['deploy_eligible'], True)
    require(report['deploy_reason'].startswith('green, inventory matches'), 'Ring 3a deploy_reason')
    equal('Ring 3a check-set', report['checkset']['digest'], q['ring3a']['checkset_digest'])
    require(report['rows'], 'Ring 3a rows')
    inventory = report.get('inventory')
    require(isinstance(inventory, dict), 'Ring 3a inventory')
    equal('Ring 3a inventory.match', inventory.get('match'), True)
    equal('Ring 3a inventory.mismatches', inventory.get('mismatches'), [])
    for row in report['rows']:
        equal('Ring 3a row status', row['status'], 'passed')
        equal('Ring 3a row attempts', row['attempts'], 1)
    equal('Ring 3a version', report['binary']['version_cli'], tag)
    equal('Ring 3a executable', report['binary']['sha256'], exe['sha256'])
    for key, expected in [('result', 'PASS'), ('failed', 0), ('version', tag), ('image_config_digest', q['identity']['config_digest']), ('executable_sha256', exe['sha256'])]:
        equal('startup ' + key, startup[key], expected)
    require(type(startup['passed']) is int and startup['passed'] >= 1, 'startup passed count')

    def hashes(value, key=''):
        if isinstance(value, dict):
            for k, v in value.items():
                hashes(v, k)
        elif isinstance(value, list):
            for v in value:
                hashes(v, key)
        elif isinstance(value, str):
            if 'sha256' in key or key in ('checkset_digest',):
                require(HEX.fullmatch(value), 'sha256 syntax')
            elif key.endswith('digest') and value.startswith('sha256:'):
                require(DIGEST.fullmatch(value), 'digest syntax')
    hashes(q)
    for name in ('image-qualification.json', 'ring3a-report.json', 'startup-check.json'):
        data = (assets / name).read_bytes()
        require(not re.search(rb'eyJ|Bearer |password', data, re.I), 'secret scan')


def prepare(work, tag=None, qualification_sha256=None):
    tag = tag if tag is not None else os.environ.get('TAG', '')
    pin = qualification_sha256 if qualification_sha256 is not None else os.environ.get('QUALIFICATION_SHA256', '')
    if not TAG.fullmatch(tag) or not re.fullmatch(r'[0-9a-fA-F]{64}', pin):
        raise UsageError('TAG or QUALIFICATION_SHA256 has invalid syntax')
    pin = pin.lower()
    work = Path(work).absolute()
    work.mkdir(parents=True, exist_ok=True)
    (work / 'prepared.json').unlink(missing_ok=True)
    release = gh_api(REPO + '/releases/tags/' + tag)
    equal('release draft', release['draft'], False)
    equal('release prerelease', release['prerelease'], True)
    equal('release tag', release['tag_name'], tag)
    selected = {}
    names = required_assets(tag)
    for asset in release['assets']:
        if asset['name'] in names:
            require(asset['name'] not in selected, 'duplicate required asset')
            require(type(asset['id']) is int and asset['id'] > 0 and type(asset['size']) is int and asset['size'] >= 0, 'asset metadata')
            selected[asset['name']] = {k: asset[k] for k in ('id', 'name', 'size')}
    equal('required assets', sorted(selected), sorted(names))
    obj = gh_api(REPO + '/git/ref/tags/' + tag)['object']
    seen = set()
    while obj['type'] == 'tag':
        require(obj['sha'] not in seen and len(seen) < 16, 'tag peel cycle')
        require(re.fullmatch(r'[0-9a-f]{40}', obj['sha']), 'tag SHA')
        seen.add(obj['sha'])
        obj = gh_api(REPO + '/git/tags/' + obj['sha'])['object']
    equal('tag object type', obj['type'], 'commit')
    commit = obj['sha']
    require(re.fullmatch(r'[0-9a-f]{40}', commit), 'source commit syntax')
    assets = work / 'assets'
    assets.mkdir(exist_ok=True)
    for name, asset in selected.items():
        path = assets / name
        gh_api(REPO + '/releases/assets/' + str(asset['id']), path)
        equal('asset size ' + name, path.stat().st_size, asset['size'])
        asset['sha256'] = file_sha(path)
    checksums(assets / 'SHA256SUMS', names[:3], assets)
    checksums(assets / 'image-qualification.SHA256SUMS', ['image-qualification.json', 'ring3a-report.json', 'startup-check.json'], assets)
    equal('qualification input SHA256', file_sha(assets / 'image-qualification.json'), pin)
    archive = Archive(assets / names[1])
    q = read_json(assets / 'image-qualification.json')
    validate_record(q, read_json(assets / 'provenance.json'), read_json(assets / 'ring3a-report.json'),
                    read_json(assets / 'startup-check.json'), assets, tag, commit, archive)
    result = {'tag': tag, 'qualification_sha256': pin, 'identity': archive.identity,
              'descriptor': archive.descriptor, 'archive': str(assets / names[1]),
              'archive_sha256': file_sha(assets / names[1]), 'source_commit': commit,
              'release': {'id': release['id'], 'tag': tag, 'target_commitish': release['target_commitish'],
                          'assets': [selected[name] for name in names]}}
    write_json(work / 'prepared.json', result)
    return result


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Registry:
    def __init__(self, base='https://ghcr.io', user=None, token=None, timeout=10):
        parsed = urllib.parse.urlsplit(base if '://' in base else 'https://' + base)
        self.loopback = parsed.hostname in ('localhost', '127.0.0.1')
        require(parsed.scheme == 'https' or (parsed.scheme == 'http' and self.loopback), 'registry scheme')
        require(not parsed.username and not parsed.password and parsed.path in ('', '/') and not parsed.query and not parsed.fragment, 'registry base')
        self.base = parsed.scheme + '://' + parsed.netloc
        self.host = parsed.netloc
        self.user, self.secret, self.timeout = user, token, timeout
        self.tokens = {}
        self.bearer = None
        self.opener = urllib.request.build_opener(NoRedirect)

    def raw(self, url, headers=None, method='GET'):
        try:
            with self.opener.open(urllib.request.Request(url, headers=headers or {}, method=method), timeout=self.timeout) as r:
                return r.status, r.headers, r.read()
        except urllib.error.HTTPError as e:
            return e.code, e.headers, e.read()
        except (OSError, ValueError):
            raise Unavailable('registry request unavailable') from None

    def request(self, path, method='GET'):
        headers = {'Accept': ', '.join((*MANIFESTS, *INDEXES))}
        if self.bearer:
            headers['Authorization'] = 'Bearer ' + self.bearer
        status, response_headers, body = self.raw(self.base + '/v2/' + IMAGE + path, headers, method)
        if status == 401:
            challenge = response_headers.get('WWW-Authenticate', '')
            if not challenge.lower().startswith('bearer '):
                raise Unavailable('no access to the package: missing bearer challenge')
            fields = dict(re.findall(r'(\w+)="([^"]*)"', challenge))
            realm = fields.get('realm', '')
            parsed = urllib.parse.urlsplit(realm)
            if not ((parsed.scheme == 'https' and parsed.netloc == urllib.parse.urlsplit(self.base).netloc)
                    or (self.loopback and parsed.scheme == 'http' and parsed.netloc == self.host)):
                raise Unavailable('invalid registry token realm')
            scope = 'repository:' + IMAGE + (':pull,push' if self.user else ':pull')
            key = (realm, fields.get('service', ''), scope)
            if key not in self.tokens:
                auth = {}
                if self.user:
                    auth['Authorization'] = 'Basic ' + base64.b64encode((self.user + ':' + (self.secret or '')).encode()).decode()
                query = urllib.parse.urlencode({'service': key[1], 'scope': scope})
                ts, _, tb = self.raw(realm + ('&' if '?' in realm else '?') + query, auth)
                if ts in (401, 403):
                    raise Unavailable('no access to the package')
                if ts != 200:
                    raise Unavailable('registry token service unavailable')
                try:
                    obj = json.loads(tb)
                    token = obj.get('token') or obj.get('access_token')
                    if not isinstance(token, str) or not token:
                        raise ValueError()
                except (ValueError, AttributeError):
                    raise Unavailable('invalid registry token response') from None
                self.tokens[key] = token
            self.bearer = self.tokens[key]
            headers['Authorization'] = 'Bearer ' + self.bearer
            status, response_headers, body = self.raw(self.base + '/v2/' + IMAGE + path, headers, method)
        if status in (401, 403):
            raise Unavailable('no access to the package')
        return status, response_headers, body

    def manifest_state(self, reference):
        require(TAG.fullmatch(reference) or DIGEST.fullmatch(reference), 'registry reference')
        head_status, _, _ = self.request('/manifests/' + reference, 'HEAD')
        if head_status not in (200, 404):
            raise Unavailable(f'registry manifest HEAD HTTP {head_status}')
        status, headers, body = self.request('/manifests/' + reference)
        if status == 404:
            try:
                errors = json.loads(body)['errors']
                if errors and all(e['code'] in ('MANIFEST_UNKNOWN', 'NAME_UNKNOWN') for e in errors):
                    return 'absent', None
            except (ValueError, KeyError, TypeError):
                pass
            raise Unavailable('unexpected registry 404 response')
        if status != 200:
            raise Unavailable(f'registry manifest HTTP {status}')
        try:
            obj = json.loads(body)
            media = headers.get('Content-Type', '').split(';')[0]
            require(media in (*MANIFESTS, *INDEXES) and obj['schemaVersion'] == 2, 'registry manifest format')
            if media in MANIFESTS:
                require(DIGEST.fullmatch(obj['config']['digest']), 'registry config descriptor')
            else:
                require(isinstance(obj['manifests'], list), 'registry index')
            digest = 'sha256:' + sha(body)
            equal('registry content digest', headers.get('Docker-Content-Digest', digest), digest)
            return 'present', (digest, media, body)
        except (ValueError, KeyError, TypeError, CheckFailed):
            raise Unavailable('invalid registry manifest response') from None

    def config(self, digest):
        require(DIGEST.fullmatch(digest), 'config digest syntax')
        path = '/blobs/' + digest
        url = self.base + '/v2/' + IMAGE + path
        status, headers, body = self.request(path)
        registry = urllib.parse.urlsplit(self.base)

        def origin(parsed):
            return parsed.scheme, parsed.hostname, parsed.port or (443 if parsed.scheme == 'https' else 80)

        redirects = 0
        while status in (301, 302, 303, 307, 308):
            if redirects == 3:
                raise Unavailable('registry blob redirect limit exceeded')
            location = headers.get('Location')
            if not location:
                raise Unavailable('registry blob redirect missing location')
            try:
                url = urllib.parse.urljoin(url, location)
                target = urllib.parse.urlsplit(url)
                loopback_http = (self.loopback and target.scheme == 'http'
                                 and target.hostname in ('localhost', '127.0.0.1', '::1'))
                if (not target.hostname or target.username is not None or target.password is not None
                        or not (target.scheme == 'https' or loopback_http)):
                    raise ValueError()
                same_origin = origin(target) == origin(registry)
            except ValueError:
                raise Unavailable('invalid registry blob redirect target') from None
            auth = {}
            if same_origin and self.bearer:
                auth['Authorization'] = 'Bearer ' + self.bearer
            # Redirect storage endpoints never participate in registry token exchange.
            status, headers, body = self.raw(url, auth)
            redirects += 1
        if status != 200:
            raise Unavailable(f'registry config HTTP {status}')
        equal('registry config digest', 'sha256:' + sha(body), digest)
        try:
            return json.loads(body)
        except ValueError:
            raise Unavailable('invalid registry config JSON') from None

    def has_blob(self, digest):
        status, _, _ = self.request('/blobs/' + digest, 'HEAD')
        if status not in (200, 404):
            raise Unavailable(f'registry blob HTTP {status}')
        return status == 200


def registry_for(base=None, authenticated=False):
    base = base or os.environ.get('REGISTRY', 'https://ghcr.io')
    if '://' not in base:
        base = ('http://' if base.split(':')[0] in ('localhost', '127.0.0.1') else 'https://') + base
    registry = Registry(base, os.environ.get('REGISTRY_USER') if authenticated else None,
                        os.environ.get('REGISTRY_TOKEN') if authenticated else None)
    require(registry.host == 'ghcr.io' or registry.loopback, 'registry host')
    if authenticated and not registry.loopback and (not registry.user or not registry.secret):
        raise UsageError('REGISTRY_USER and REGISTRY_TOKEN are required')
    return registry


def check_remote(registry, tag, identity):
    digest = identity['platform_manifest_digest']
    for reference in (tag, digest):
        state, result = registry.manifest_state(reference)
        equal('registry state', state, 'present')
        equal('registry manifest digest', result[0], digest)
        require(result[1] in MANIFESTS, 'single-platform registry manifest')
        manifest = json.loads(result[2])
        equal('registry config', manifest['config']['digest'], identity['config_digest'])
        if 'layers' in identity:
            equal('registry layers', [d['digest'] for d in manifest['layers']], [d['digest'] for d in identity['layers']])
    config = registry.config(identity['config_digest'])
    equal('registry DiffIDs', config['rootfs']['diff_ids'], identity['diff_ids'])
    equal('registry platform', config['os'] + '/' + config['architecture'], identity['platform'])
    equal('registry user', config['config']['User'], identity['user'])
    equal('registry entrypoint', config['config']['Entrypoint'], identity['entrypoint'])


def run_command(argv, env=None, input_text=None):
    try:
        result = subprocess.run(argv, input=input_text, capture_output=True, text=True, env=env, check=False)
    except OSError:
        raise UsageError('required executable unavailable') from None
    if result.returncode != 0:
        tool = Path(argv[0]).name
        # Crane and login output can include credentials or auth configuration.
        redacted = (tool in ('crane', Path(os.environ.get('CRANE', 'crane')).name)
                    or 'login' in argv[1:3])
        stderr = '' if redacted else result.stderr[-300:]
        message = f'{tool} command exit status: {result.returncode}'
        if stderr:
            message += ': ' + stderr
        raise CheckFailed(message, stderr=stderr)
    return result.stdout


def publish(work, registry=None):
    work = Path(work)
    output = work / 'publication.json'
    output.unlink(missing_ok=True)
    prepared = read_json(work / 'prepared.json')
    require(TAG.fullmatch(prepared['tag']), 'prepared tag')
    equal('archive SHA256', file_sha(prepared['archive']), prepared['archive_sha256'])
    archive = Archive(prepared['archive'])
    equal('prepared identity', prepared['identity'], archive.identity)
    registry = registry or registry_for(authenticated=True)
    state, current = registry.manifest_state(prepared['tag'])
    digest = archive.identity['platform_manifest_digest']
    uploaded, existing = [], []
    if state == 'present':
        equal('existing tag digest', current[0], digest)
        require(current[1] in MANIFESTS, 'existing tag manifest type')
        outcome = 'verified-existing'
    else:
        equal('initial tag state', state, 'absent')
        layout = work / 'push-layout'
        if layout.exists():
            shutil.rmtree(layout)
        archive.layout(layout)
        for d in [archive.manifest['config'], *archive.manifest['layers']]:
            (existing if registry.has_blob(d['digest']) else uploaded).append(d['digest'])
        crane = os.environ.get('CRANE', 'crane')
        with tempfile.TemporaryDirectory(prefix='rrule-auth-') as authdir:
            os.chmod(authdir, 0o700)
            env = os.environ.copy()
            env['DOCKER_CONFIG'] = authdir
            secret = env.pop('REGISTRY_TOKEN', '')
            env.pop('GH_TOKEN', None)
            env.pop('GITHUB_TOKEN', None)
            if not registry.loopback or registry.user:
                run_command([crane, 'auth', 'login', registry.host, '-u', registry.user, '--password-stdin'], env, secret + '\n')
            # Keep this read adjacent to the only write.
            last_state, _ = registry.manifest_state(prepared['tag'])
            equal('pre-push tag state', last_state, 'absent')
            stdout = run_command([crane, 'push', *(['--insecure'] if registry.loopback else []),
                                  str(layout), registry.host + '/' + IMAGE + ':' + prepared['tag']], env)
            lines = stdout.strip().splitlines()
            printed = re.search(r'@(sha256:[0-9a-f]{64})\Z', lines[-1]) if lines else None
            require(printed is not None, 'crane printed digest')
            equal('crane printed digest', printed[1], digest)
        outcome = 'pushed'
    try:
        check_remote(registry, prepared['tag'], archive.identity)
    except CheckFailed as e:
        raise CheckFailed(f'{e}; tag may have been changed by another writer; no publication record written') from None
    record = {'schema': 'rrule-image-publication/1', 'tag': prepared['tag'], 'image_ref': registry.host + '/' + IMAGE,
              'manifest_digest': digest, 'manifest_media_type': archive.descriptor['mediaType'], 'outcome': outcome,
              'identity': archive.identity, 'qualification_sha256': prepared['qualification_sha256'],
              'release': prepared['release'], 'source_commit': prepared['source_commit'],
              'blobs_uploaded': uploaded, 'blobs_already_present': existing,
              'run_url': os.environ.get('RUN_URL', ''),
              'created_at': datetime.datetime.now(datetime.timezone.utc).isoformat().replace('+00:00', 'Z')}
    write_json(output, record)
    return record


def verify(publication, startup_argv, base=None):
    record = read_json(publication)
    equal('publication schema', record['schema'], 'rrule-image-publication/1')
    registry = registry_for(base)
    equal('publication image reference', record['image_ref'], registry.host + '/' + IMAGE)
    identity = dict(record['identity'], platform_manifest_digest=record['manifest_digest'])
    check_remote(registry, record['tag'], identity)
    argv = json.loads(startup_argv)
    if not (isinstance(argv, list) and argv and all(isinstance(v, str) for v in argv)):
        raise UsageError('startup argv must be a non-empty string list')
    if not any('{image}' in v for v in argv):
        raise UsageError('startup argv requires {image}')
    image = registry.host + '/' + IMAGE
    pinned = image + '@' + record['manifest_digest']
    has_config = any('{config}' in v for v in argv)
    argv = [v.replace('{image}', pinned).replace('{config}', identity['config_digest']) for v in argv]
    if '--out' not in argv or argv.index('--out') + 1 >= len(argv):
        raise UsageError('startup --out is required')
    out = Path(argv[argv.index('--out') + 1])
    if out.exists() and (not out.is_dir() or any(out.iterdir())):
        raise UsageError('startup --out must be absent or empty')
    if has_config and '--expect-config-digest' not in argv:
        argv += ['--expect-config-digest', identity['config_digest']]
    with tempfile.TemporaryDirectory(prefix='rrule-pull-') as authdir:
        env = os.environ.copy()
        for key in ('REGISTRY_TOKEN', 'REGISTRY_USER', 'GH_TOKEN', 'GITHUB_TOKEN'):
            env.pop(key, None)
        env['DOCKER_CONFIG'] = authdir

        def local_id(ref):
            try:
                result = subprocess.run(['docker', 'image', 'inspect', ref, '--format', '{{.Id}}'],
                                        env=env, capture_output=True, text=True, check=False)
            except OSError:
                raise UsageError('cannot inspect local image reference') from None
            if result.returncode == 0:
                return result.stdout.strip()
            if re.fullmatch(r'(?is)\s*(?:Error response from daemon: |Error: )?No such image: [^\r\n]+\s*', result.stderr):
                return None
            raise UsageError('cannot determine local image reference state')

        refs = [image + ':' + record['tag'], pinned]
        before = {ref: local_id(ref) for ref in refs}
        allowed = (record['manifest_digest'], identity['config_digest'])
        if any(value is not None and value not in allowed for value in before.values()):
            raise UsageError('local image reference conflicts with publication')
        for ref in refs:
            run_command(['docker', 'pull', ref], env)
        pulled_refs = [ref for ref in refs if before[ref] is None and local_id(ref) is not None]
        observed = local_id(pinned)
        require(observed in allowed, 'pulled image identity')
        run_command(argv, env)
        result = read_json(out / 'startup-check.json')
        for key, expected in [('result', 'PASS'), ('failed', 0), ('version', record['tag']),
                              ('image_ref', pinned), ('image_config_digest', identity['config_digest'])]:
            equal('startup ' + key, result[key], expected)
        require(type(result['passed']) is int and result['passed'] >= 1, 'startup passed count')
    return {'result': 'PASS', 'image': image, 'manifest_digest': record['manifest_digest'],
            'pulled_refs': pulled_refs,
            'note': 'verify does not remove images; remove pulled_refs deliberately if unwanted'}


def inspect(tag, base=None):
    registry = registry_for(base)
    state, result = registry.manifest_state(tag)
    equal('inspect manifest state', state, 'present')
    require(result[1] in MANIFESTS, 'inspect single manifest')
    manifest = json.loads(result[2])
    return {'digest': result[0], 'media_type': result[1], 'config_digest': manifest['config']['digest'],
            'config': registry.config(manifest['config']['digest'])}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    subs = parser.add_subparsers(dest='command', required=True)
    for name in ('prepare', 'publish'):
        sub = subs.add_parser(name)
        sub.add_argument('--work', default=os.environ.get('WORK'))
    sub = subs.add_parser('verify')
    sub.add_argument('--publication', required=True)
    sub.add_argument('--startup-check', required=True)
    sub.add_argument('--registry')
    sub = subs.add_parser('inspect', help='metadata diagnostic only')
    sub.add_argument('--tag', required=True)
    sub.add_argument('--registry')
    args = parser.parse_args(argv)
    try:
        if args.command in ('prepare', 'publish'):
            if not args.work:
                raise UsageError('WORK or --work is required')
            result = prepare(args.work) if args.command == 'prepare' else publish(args.work)
            print(json.dumps({'result': 'PASS', 'tag': result['tag']}))
        elif args.command == 'verify':
            print(json.dumps(verify(args.publication, args.startup_check, args.registry)))
        else:
            print(json.dumps(inspect(args.tag, args.registry)))
        return 0
    except UsageError as e:
        print(str(e), file=sys.stderr)
        return 2
    except (CheckFailed, OSError, ValueError, KeyError, TypeError, tarfile.TarError) as e:
        # Malformed evidence may contain arbitrary strings; only our controlled errors are printed.
        message = str(e) if isinstance(e, CheckFailed) else 'invalid or unreadable evidence'
        for key in ('REGISTRY_TOKEN', 'GH_TOKEN', 'GITHUB_TOKEN'):
            secret = os.environ.get(key)
            if secret:
                message = message.replace(secret, '[redacted]')
        print(message, file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
