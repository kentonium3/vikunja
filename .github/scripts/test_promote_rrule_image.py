#!/usr/bin/env python3
"""Self-contained offline tests; set CRANE to enable local Docker integration."""

import contextlib
import copy
import gzip
import hashlib
import http.server
import http.client
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile
import threading
import time
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location('promote_rrule_image', Path(__file__).with_name('promote_rrule_image.py'))
p = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(p)
TAG = 'v2.8.0-rrule.5'
COMMIT = 'a' * 40
TOKEN = 'private-test-credential-619'


def encoded(obj):
    return (json.dumps(obj, sort_keys=True, indent=2) + '\n').encode()


def tar_bytes(files):
    stream = io.BytesIO()
    with tarfile.open(fileobj=stream, mode='w') as tar:
        for name, data in files.items():
            info = tarfile.TarInfo(name)
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
    return stream.getvalue()


def image_files(binary=b'preview executable', diffid=None, two=False, raw=None):
    files = {'oci-layout': encoded({'imageLayoutVersion': '1.0.0'})}

    def blob(data, media, **extra):
        digest = 'sha256:' + p.sha(data)
        files['blobs/sha256/' + digest[7:]] = data
        return dict(digest=digest, size=len(data), mediaType=media, **extra)

    raw = raw if raw is not None else tar_bytes({p.TARGET: binary})
    layer = blob(gzip.compress(raw, mtime=0), 'application/vnd.oci.image.layer.v1.tar+gzip')
    config = {'os': 'linux', 'architecture': 'amd64',
              'config': {'User': '1000', 'Entrypoint': ['/' + p.TARGET],
                         'Labels': {'org.opencontainers.image.revision': COMMIT}},
              'rootfs': {'type': 'layers', 'diff_ids': [diffid or 'sha256:' + p.sha(raw)]}}
    cfg = blob(encoded(config), 'application/vnd.oci.image.config.v1+json')
    manifest = {'schemaVersion': 2, 'mediaType': p.MANIFEST, 'config': cfg, 'layers': [layer]}
    desc = blob(encoded(manifest), p.MANIFEST, platform={'os': 'linux', 'architecture': 'amd64'})
    nested = {'schemaVersion': 2, 'mediaType': p.INDEX, 'manifests': [desc] * (2 if two else 1)}
    index = blob(encoded(nested), p.INDEX)
    files['index.json'] = encoded({'schemaVersion': 2, 'manifests': [index]})
    return files


class Bundle:
    def __init__(self, root, tag=TAG):
        self.root = Path(root)
        self.tag = tag
        self.names = p.required_assets(tag)
        archive = gzip.compress(tar_bytes(image_files()), mtime=0)
        self.assets = {self.names[0]: b'zip fixture', self.names[1]: archive}
        archive_path = self.root / 'fixture.tar.gz'
        archive_path.write_bytes(archive)
        self.image = p.Archive(archive_path)
        identity = self.image.identity
        exe = p.sha(self.image.executable)
        self.provenance = {'schema': 'i5-preview-provenance/1', 'version': tag, 'platform': 'linux/amd64',
                           'source': {'commit': COMMIT}, 'executable_sha256': exe,
                           'image': {'platform_manifest': identity['platform_manifest_digest'],
                                     'config_digest': identity['config_digest'], 'platform': 'linux/amd64',
                                     'user': '1000', 'entrypoint': ['/' + p.TARGET],
                                     'embedded_binary_sha256': exe, 'embedded_binary_equals_zip_executable': True}}
        self.report = {'verdict': 'green', 'deploy_eligible': True, 'deploy_reason': 'green, inventory matches',
                       'checkset': {'digest': p.CHECKSET},
                       'inventory': {'path': 'inventory.json', 'match': True, 'mismatches': []},
                       'rows': [{'status': 'passed', 'attempts': 1}],
                       'binary': {'version_cli': tag, 'sha256': exe, 'zip_sha256': p.sha(self.assets[self.names[0]])}}
        self.startup = {'executable_sha256': exe, 'result': 'PASS', 'failed': 0, 'passed': 1, 'version': tag, 'image_config_digest': identity['config_digest']}
        self.q = {'schema': 'rrule-image-qualification/1', 'tag': tag,
                  'mode': 'extracted-executable' if tag == TAG else 'zip-executable',
                  'created_at': '2026-11-28T00:00:00Z',
                  'tool': {'path': 'qualify.py', 'commit': COMMIT, 'clean': True},
                  'source_commit': COMMIT, 'release_assets': {}, 'identity': identity,
                  'executable': {'path_in_image': '/' + p.TARGET, 'sha256': exe, 'size_bytes': len(self.image.executable),
                                 'expected_from': 'provenance.image.embedded_binary_sha256' if tag == TAG else 'provenance.executable_sha256'},
                  'ring3a': {'checkset_digest': p.CHECKSET}, 'startup_check': {}}
        self.release = {'id': 34, 'draft': False, 'prerelease': True, 'tag_name': tag, 'target_commitish': 'main', 'assets': []}
        self.annotated = False
        self.commit = COMMIT
        self.refresh()

    def refresh(self):
        self.assets['provenance.json'] = encoded(self.provenance)
        self.assets['ring3a-report.json'] = encoded(self.report)
        self.assets['startup-check.json'] = encoded(self.startup)
        self.q['release_assets'] = {key: {'name': name, 'sha256': p.sha(self.assets[name])}
                                    for key, name in zip(('zip', 'archive', 'provenance'), self.names)}
        self.q['ring3a']['report_sha256'] = p.sha(self.assets['ring3a-report.json'])
        self.q['startup_check']['result_sha256'] = p.sha(self.assets['startup-check.json'])
        self.assets['image-qualification.json'] = encoded(self.q)
        self.pin = p.sha(self.assets['image-qualification.json'])
        self.sums()

    def sums(self):
        for name, names in [('SHA256SUMS', self.names[:3]),
                            ('image-qualification.SHA256SUMS', ['image-qualification.json', 'ring3a-report.json', 'startup-check.json'])]:
            self.assets[name] = ''.join(p.sha(self.assets[n]) + '  ' + n + '\n' for n in names).encode()
        self.metadata()

    def metadata(self):
        self.release['assets'] = [{'id': i + 1, 'name': n, 'size': len(self.assets[n])} for i, n in enumerate(self.names)]

    def gh(self, path, output=None):
        if '/releases/assets/' in path:
            i = int(path.rsplit('/', 1)[1]) - 1
            Path(output).write_bytes(self.assets[self.names[i]])
        elif '/releases/tags/' in path:
            return copy.deepcopy(self.release)
        elif '/git/ref/tags/' in path:
            return {'object': {'type': 'tag' if self.annotated else 'commit', 'sha': 'b' * 40 if self.annotated else self.commit}}
        elif '/git/tags/' in path:
            return {'object': {'type': 'commit', 'sha': self.commit}}
        else:
            raise AssertionError(path)

    def prepare(self):
        with mock.patch.object(p, 'gh_api', side_effect=self.gh):
            return p.prepare(self.root / 'work', self.tag, self.pin)


class PrepareTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.bundle = Bundle(self.temp.name)

    def rejected(self, text=None):
        with self.assertRaises((p.CheckFailed, KeyError, ValueError), msg=text):
            self.bundle.prepare()
        self.assertFalse((Path(self.temp.name) / 'work/prepared.json').exists())

    def test_positive_extra_unrelated_asset_ignored_and_annotated_tag_peeled(self):
        b = self.bundle
        b.annotated = True
        b.release['assets'].append({'name': 'banner.png', 'id': 999, 'size': 17})
        prepared = b.prepare()
        self.assertEqual(prepared['source_commit'], COMMIT)
        self.assertEqual(len(prepared['release']['assets']), 8)
        self.assertFalse((Path(self.temp.name) / 'work/assets/banner.png').exists())

    def test_positive_zip_executable(self):
        self.bundle = Bundle(self.temp.name, 'v2.8.0-rrule.6')
        self.bundle.prepare()

    # Risk (rrule.13): the tag pattern pinned the v2.8.0 base and refused a release on a newer upstream base.
    def test_positive_zip_executable_on_a_newer_v2_base(self):
        self.bundle = Bundle(self.temp.name, 'v2.9.1-rrule.13')
        self.assertEqual(self.bundle.prepare()['tag'], 'v2.9.1-rrule.13')

    def test_provenance_entrypoint_string_accepted(self):
        self.bundle.provenance['image']['entrypoint'] = '/' + p.TARGET
        self.bundle.refresh()
        self.bundle.prepare()

    def test_provenance_entrypoint_list_accepted(self):
        self.bundle.provenance['image']['entrypoint'] = ['/' + p.TARGET]
        self.bundle.refresh()
        self.bundle.prepare()

    def test_provenance_entrypoint_nonmatching_string_refused(self):
        self.bundle.provenance['image']['entrypoint'] = '/wrong'
        self.bundle.refresh()
        with self.assertRaisesRegex(p.CheckFailed, r'provenance image\.entrypoint'):
            self.bundle.prepare()
        self.assertFalse((Path(self.temp.name) / 'work/prepared.json').exists())

    def test_provenance_entrypoint_invalid_type_refused(self):
        for value in (None, 123, True, {'path': '/' + p.TARGET}):
            with self.subTest(value=value):
                self.bundle.provenance['image']['entrypoint'] = value
                self.bundle.refresh()
                with self.assertRaisesRegex(p.CheckFailed, r'provenance image\.entrypoint'):
                    self.bundle.prepare()
                self.assertFalse((Path(self.temp.name) / 'work/prepared.json').exists())

    def test_bad_tags_and_sha_fail_before_gh(self):
        with mock.patch.object(p, 'gh_api') as gh:
            for tag in ('v2.8.0-rrule.5;rm', 'latest', 'v2.8.0-rrule.', 'v3.0.0-rrule.1', 'v2.9-rrule.1'):
                with self.subTest(tag=tag), self.assertRaises(p.UsageError):
                    p.prepare(self.temp.name, tag, 'a' * 64)
            with self.assertRaises(p.UsageError):
                p.prepare(self.temp.name, TAG, 'wrong')
            gh.assert_not_called()

    def test_draft_release(self):
        self.bundle.release['draft'] = True
        self.rejected()

    def test_non_prerelease(self):
        self.bundle.release['prerelease'] = False
        self.rejected()

    def test_missing_required_asset(self):
        self.bundle.release['assets'].pop()
        self.rejected()

    def test_duplicate_required_asset(self):
        self.bundle.release['assets'].append(self.bundle.release['assets'][0])
        self.rejected()

    def test_asset_size_mismatch(self):
        self.bundle.release['assets'][0]['size'] += 1
        self.rejected()

    def test_tag_commit_differs_from_provenance(self):
        self.bundle.commit = 'c' * 40
        self.rejected()

    def test_checksum_extra_missing_and_path(self):
        for change in ('extra', 'missing', 'path'):
            with self.subTest(change=change):
                self.bundle.sums()
                original = self.bundle.assets['SHA256SUMS']
                if change == 'extra':
                    value = original + b'a' * 64 + b'  unrelated\n'
                elif change == 'missing':
                    value = b'\n'.join(original.splitlines()[:-1]) + b'\n'
                else:
                    value = original.replace(self.bundle.names[0].encode(), b'../bad')
                self.bundle.assets['SHA256SUMS'] = value
                self.bundle.metadata()
                self.rejected()

    def test_qualification_input_sha_mismatch(self):
        self.bundle.pin = 'f' * 64
        self.rejected()

    def test_record_mode_restriction(self):
        self.bundle = Bundle(self.temp.name, 'v2.8.0-rrule.6')
        self.bundle.q['mode'] = 'extracted-executable'
        self.bundle.refresh()
        self.rejected()

    def test_record_checkset_pin(self):
        self.bundle.q['ring3a']['checkset_digest'] = 'f' * 64
        self.bundle.refresh()
        self.rejected()

    def test_record_deploy_eligible(self):
        self.bundle.report['deploy_eligible'] = False
        self.bundle.refresh()
        self.rejected()

    def test_record_attempts(self):
        self.bundle.report['rows'][0]['attempts'] = 2
        self.bundle.refresh()
        self.rejected()

    def test_report_inventory_missing(self):
        del self.bundle.report['inventory']
        self.bundle.refresh()
        with self.assertRaisesRegex(p.CheckFailed, 'Ring 3a inventory:'):
            self.bundle.prepare()
        self.assertFalse((Path(self.temp.name) / 'work/prepared.json').exists())

    def test_report_inventory_mismatches(self):
        self.bundle.report['inventory']['mismatches'] = ['missing required ID']
        self.bundle.refresh()
        with self.assertRaisesRegex(p.CheckFailed, r'Ring 3a inventory\.mismatches:'):
            self.bundle.prepare()
        self.assertFalse((Path(self.temp.name) / 'work/prepared.json').exists())

    def test_record_startup_fail(self):
        self.bundle.startup['result'] = 'FAIL'
        self.bundle.refresh()
        self.rejected()

    def test_record_identity_mismatch(self):
        self.bundle.q['identity'] = dict(self.bundle.image.identity, user='0')
        self.bundle.refresh()
        self.rejected()

    def test_companion_hash_mismatch(self):
        self.bundle.q['ring3a']['report_sha256'] = '0' * 64
        self.bundle.assets['image-qualification.json'] = encoded(self.bundle.q)
        self.bundle.pin = p.sha(self.bundle.assets['image-qualification.json'])
        self.bundle.sums()
        self.rejected()

    def test_missing_required_record_field(self):
        del self.bundle.q['created_at']
        self.bundle.refresh()
        self.rejected()

    def test_report_inventory_match_false(self):
        self.bundle.report['inventory']['match'] = False
        self.bundle.refresh()
        with self.assertRaisesRegex(p.CheckFailed, r'Ring 3a inventory\.match:'):
            self.bundle.prepare()
        self.assertFalse((Path(self.temp.name) / 'work/prepared.json').exists())

    def test_empty_rows_refused(self):
        self.bundle.report['rows'] = []
        self.bundle.refresh()
        self.rejected()

    def test_startup_config_mismatch(self):
        self.bundle.startup['image_config_digest'] = 'sha256:' + 'f' * 64
        self.bundle.refresh()
        self.rejected()

    def test_secret_pattern_refused(self):
        self.bundle.report['note'] = 'Bearer fake'
        self.bundle.refresh()
        self.rejected()


class ArchiveTests(unittest.TestCase):
    def check_archive(self, files):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'image.tar.gz'
            path.write_bytes(gzip.compress(tar_bytes(files), mtime=0))
            return p.Archive(path)

    def test_positive_nested_oci(self):
        image = self.check_archive(image_files())
        self.assertEqual(image.identity['platform'], 'linux/amd64')
        self.assertEqual(image.executable, b'preview executable')

    def test_blob_digest_change(self):
        files = image_files()
        name = next(n for n in files if n.startswith('blobs/'))
        files[name] += b'x'
        with self.assertRaisesRegex(p.CheckFailed, 'blob digest'):
            self.check_archive(files)

    def test_blob_size_change(self):
        files = image_files()
        index = json.loads(files['index.json'])
        index['manifests'][0]['size'] += 1
        files['index.json'] = encoded(index)
        with self.assertRaisesRegex(p.CheckFailed, 'blob size'):
            self.check_archive(files)

    def test_diffid_mismatch(self):
        with self.assertRaisesRegex(p.CheckFailed, 'DiffID'):
            self.check_archive(image_files(diffid='sha256:' + '0' * 64))

    def test_two_runtime_manifests(self):
        with self.assertRaisesRegex(p.CheckFailed, 'runtime manifest count'):
            self.check_archive(image_files(two=True))

    def test_executable_symlink_and_parent_hardlink_refused(self):
        for name, kind in [(p.TARGET, tarfile.SYMTYPE), ('app', tarfile.LNKTYPE)]:
            with self.subTest(name=name):
                stream = io.BytesIO()
                with tarfile.open(fileobj=stream, mode='w') as contents:
                    info = tarfile.TarInfo(name)
                    info.type = kind
                    info.linkname = 'elsewhere'
                    contents.addfile(info)
                with self.assertRaises(p.CheckFailed):
                    self.check_archive(image_files(raw=stream.getvalue()))

    def test_duplicate_executable_and_whiteout_refused(self):
        for second in (p.TARGET, 'app/vikunja/.wh.vikunja', 'app/.wh..wh..opq'):
            with self.subTest(second=second):
                stream = io.BytesIO()
                with tarfile.open(fileobj=stream, mode='w') as contents:
                    for name in (p.TARGET, second):
                        info = tarfile.TarInfo(name)
                        info.size = 1
                        contents.addfile(info, io.BytesIO(b'x'))
                with self.assertRaises(p.CheckFailed):
                    self.check_archive(image_files(raw=stream.getvalue()))

    def test_layout_copy_fallback(self):
        image = self.check_archive(image_files())
        with tempfile.TemporaryDirectory() as root, mock.patch.object(p.os, 'link', side_effect=OSError('unsupported')):
            image.layout(Path(root) / 'layout')
            for path in (Path(root) / 'layout/blobs/sha256').iterdir():
                self.assertEqual(p.file_sha(path), path.name)

    def test_traversal_member(self):
        files = image_files()
        files['../outside'] = b'bad'
        with self.assertRaisesRegex(p.CheckFailed, 'archive path'):
            self.check_archive(files)


class RegistryFixture:
    """The same response fixture drives in-process and optional HTTP transports."""
    def __init__(self, image):
        self.image = image
        self.code = 200
        self.error = 'MANIFEST_UNKNOWN'
        self.challenge = False
        self.token_code = 200
        self.bad_json = False
        self.index = False
        self.calls = []
        self.responses = {}

    def response(self, path, headers, method):
        self.calls.append((path, dict(headers), method))
        if path in self.responses:
            return self.responses[path]
        if '/token?' in path:
            return self.token_code, {}, encoded({'token': 'short-lived-test-token'})
        if self.challenge and headers.get('Authorization') != 'Bearer short-lived-test-token':
            return 401, {'WWW-Authenticate': 'Bearer realm="http://127.0.0.1:5100/token",service="local",scope="repository:kentonium3/vikunja:pull"'}, b''
        if self.code != 200:
            return self.code, {}, encoded({'errors': [{'code': self.error}]})
        if '/blobs/' in path:
            digest = path.rsplit('/', 1)[1]
            return 200, {}, self.image.blobs[digest]
        body = self.image.blobs[self.image.identity['platform_manifest_digest']]
        media = p.MANIFEST
        if self.index:
            body = encoded({'schemaVersion': 2, 'manifests': []})
            media = p.INDEX
        if self.bad_json:
            body = b'not JSON'
        return 200, {'Content-Type': media, 'Docker-Content-Digest': 'sha256:' + p.sha(body)}, body

    def raw(self, url, headers=None, method='GET'):
        # Exercise the HTTP handler in a thread without binding a network socket.
        fixture = self

        class Wire:
            def __init__(self, data):
                self.input = io.BytesIO(data)
                self.output = io.BytesIO()

            def makefile(self, *args, **kwargs):
                return self.input

            def sendall(self, data):
                self.output.write(data)

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                code, response_headers, body = fixture.response(self.path, self.headers, self.command)
                self.send_response(code)
                for key, value in response_headers.items():
                    self.send_header(key, value)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                if self.command != 'HEAD':
                    self.wfile.write(body)

            do_HEAD = do_GET

            def log_message(self, *args):
                pass

        parsed = p.urllib.parse.urlsplit(url)
        path = parsed.path + ('?' + parsed.query if parsed.query else '')
        request = f'{method} {path} HTTP/1.0\r\n'
        request += ''.join(f'{key}: {value}\r\n' for key, value in (headers or {}).items())
        wire = Wire((request + '\r\n').encode())
        errors = []

        def serve():
            try:
                Handler(wire, ('127.0.0.1', 0), None)
            except Exception as error:
                errors.append(error)

        thread = threading.Thread(target=serve, daemon=True)
        thread.start()
        thread.join(timeout=2)
        if thread.is_alive() or errors:
            raise AssertionError('fake HTTP handler failed')
        response = http.client.HTTPResponse(Wire(wire.output.getvalue()), method=method)
        response.begin()
        return response.status, response.headers, response.read()


class RegistryTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.bundle = Bundle(self.temp.name)
        self.fixture = RegistryFixture(self.bundle.image)
        self.registry = p.Registry('http://127.0.0.1:5100', 'actor', TOKEN, timeout=0.02)
        self.registry.raw = self.fixture.raw

    def test_positive_manifest_and_config(self):
        state, result = self.registry.manifest_state(TAG)
        self.assertEqual(state, 'present')
        self.assertEqual(result[0], self.bundle.image.identity['platform_manifest_digest'])
        self.assertEqual(self.registry.config(self.bundle.image.identity['config_digest'])['os'], 'linux')

    def test_only_named_404_codes_absent(self):
        self.fixture.code = 404
        for code in ('MANIFEST_UNKNOWN', 'NAME_UNKNOWN'):
            self.fixture.error = code
            self.assertEqual(self.registry.manifest_state(TAG), ('absent', None))
        self.fixture.error = 'DENIED'
        with self.assertRaises(p.Unavailable):
            self.registry.manifest_state(TAG)

    def test_no_access_401_403(self):
        for code in (401, 403):
            with self.subTest(code=code):
                self.fixture.code = code
                with self.assertRaisesRegex(p.Unavailable, 'no access'):
                    self.registry.manifest_state(TAG)

    def test_429_500_errors(self):
        for code in (429, 500):
            self.fixture.code = code
            with self.subTest(code=code), self.assertRaises(p.Unavailable):
                self.registry.manifest_state(TAG)

    def test_timeout_error(self):
        registry = p.Registry('http://127.0.0.1:5100')
        with mock.patch.object(registry.opener, 'open', side_effect=TimeoutError()):
            with self.assertRaises(p.Unavailable):
                registry.manifest_state(TAG)

    def test_bad_json_error(self):
        self.fixture.bad_json = True
        with self.assertRaises(p.Unavailable):
            self.registry.manifest_state(TAG)

    def test_index_is_present(self):
        self.fixture.index = True
        self.assertEqual(self.registry.manifest_state(TAG)[1][1], p.INDEX)

    def test_bearer_exchange_basic_auth_cached_scope(self):
        self.fixture.challenge = True
        self.registry.manifest_state(TAG)
        self.registry.manifest_state(TAG)
        token_calls = [call for call in self.fixture.calls if '/token?' in call[0]]
        self.assertEqual(len(token_calls), 1)
        self.assertTrue(token_calls[0][1]['Authorization'].startswith('Basic '))
        self.assertIn('pull%2Cpush', token_calls[0][0])

    def test_anonymous_token_no_basic(self):
        self.fixture.challenge = True
        self.registry.user = None
        self.registry.secret = None
        self.registry.manifest_state(TAG)
        token_call = next(call for call in self.fixture.calls if '/token?' in call[0])
        self.assertNotIn('Authorization', token_call[1])
        self.assertNotIn('push', token_call[0])

    def test_blob_config_digest_mismatch(self):
        self.fixture.image.blobs[self.bundle.image.identity['config_digest']] = b'changed'
        with self.assertRaisesRegex(p.CheckFailed, 'config digest'):
            self.registry.config(self.bundle.image.identity['config_digest'])

    def config_redirect(self, location, body=None):
        digest = self.bundle.image.identity['config_digest']
        self.registry.bearer = 'short-lived-test-token'
        self.fixture.responses['/v2/' + p.IMAGE + '/blobs/' + digest] = (
            307, {'Location': location}, b'')
        self.fixture.responses['/storage/config'] = (
            200, {}, self.bundle.image.blobs[digest] if body is None else body)
        return digest

    def test_redirected_config_strips_cross_origin_token(self):
        digest = self.config_redirect('https://storage.example/storage/config')
        with mock.patch.object(self.registry, 'raw', wraps=self.fixture.raw) as raw:
            self.assertEqual(self.registry.config(digest)['os'], 'linux')
        self.assertEqual(raw.call_args.args[0], 'https://storage.example/storage/config')
        self.assertEqual(self.fixture.calls[0][1]['Authorization'], 'Bearer short-lived-test-token')
        self.assertNotIn('Authorization', self.fixture.calls[-1][1])

    def test_redirected_config_non_loopback_http_refused(self):
        digest = self.config_redirect('http://storage.example/storage/config')
        with self.assertRaisesRegex(p.Unavailable, 'redirect target'):
            self.registry.config(digest)
        self.assertEqual(len(self.fixture.calls), 1)

    def test_redirected_config_limit(self):
        digest = self.config_redirect('https://storage.example/hop1')
        for hop in range(1, 5):
            self.fixture.responses[f'/hop{hop}'] = (307, {'Location': f'/hop{hop + 1}'}, b'')
        with self.assertRaisesRegex(p.Unavailable, 'redirect limit'):
            self.registry.config(digest)
        self.assertEqual(len(self.fixture.calls), 4)

    def test_redirected_config_wrong_digest_refused(self):
        digest = self.config_redirect('https://storage.example/storage/config', b'changed')
        with self.assertRaisesRegex(p.CheckFailed, 'config digest'):
            self.registry.config(digest)

    def test_redirected_config_three_hops_allowed(self):
        digest = self.config_redirect('https://storage.example/hop1')
        self.fixture.responses['/hop1'] = (302, {'Location': '/hop2'}, b'')
        self.fixture.responses['/hop2'] = (308, {'Location': '/storage/config'}, b'')
        self.assertEqual(self.registry.config(digest)['os'], 'linux')
        self.assertEqual(len(self.fixture.calls), 4)

    def test_redirected_config_same_origin_keeps_token(self):
        digest = self.config_redirect('/storage/config')
        self.assertEqual(self.registry.config(digest)['os'], 'linux')
        self.assertEqual(self.fixture.calls[-1][1]['Authorization'], 'Bearer short-lived-test-token')

    def test_manifest_redirect_refused(self):
        self.fixture.responses['/v2/' + p.IMAGE + '/manifests/' + TAG] = (
            307, {'Location': 'https://storage.example/manifest'}, b'')
        with self.assertRaisesRegex(p.Unavailable, 'manifest HEAD HTTP 307'):
            self.registry.manifest_state(TAG)
        self.assertEqual(len(self.fixture.calls), 1)

    def test_token_redirect_refused(self):
        self.fixture.challenge = True
        self.fixture.token_code = 307
        with self.assertRaisesRegex(p.Unavailable, 'token service unavailable'):
            self.registry.config(self.bundle.image.identity['config_digest'])
        self.assertEqual(len(self.fixture.calls), 2)

    def test_token_denied_no_secret_in_error(self):
        self.fixture.challenge = True
        self.fixture.token_code = 403
        with self.assertRaisesRegex(p.Unavailable, 'no access') as error:
            self.registry.manifest_state(TAG)
        self.assertNotIn(TOKEN, str(error.exception))


class PublishTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.bundle = Bundle(self.root)
        self.prepared = self.bundle.prepare()
        self.work = self.root / 'work'
        self.image = self.bundle.image
        self.digest = self.image.identity['platform_manifest_digest']
        self.registry = mock.Mock()
        self.registry.host = '127.0.0.1:5100'
        self.registry.loopback = True
        self.registry.user = 'actor'
        self.registry.has_blob.return_value = False
        self.registry.config.return_value = json.loads(self.image.blobs[self.image.identity['config_digest']])
        self.present = ('present', (self.digest, p.MANIFEST, self.image.blobs[self.digest]))
        self.absent = ('absent', None)
        self.crane = self.root / 'crane'
        self.log = self.root / 'crane-log.jsonl'
        self.crane.write_text('#!/usr/bin/env python3\nimport json, os, sys\n'
                              'from pathlib import Path\n'
                              'with open(os.environ["CRANE_LOG"], "a") as f:\n'
                              ' f.write(json.dumps({"argv": sys.argv[1:], "stdin": sys.stdin.read() if sys.argv[1] == "auth" else "", "config": os.environ["DOCKER_CONFIG"], "secret_env": "REGISTRY_TOKEN" in os.environ}) + "\\n")\n'
                              'if sys.argv[1] == "push": print("image@" + os.environ["PRINT_DIGEST"])\n')
        self.crane.chmod(0o700)
        patcher = mock.patch.dict(os.environ, {'CRANE': str(self.crane), 'CRANE_LOG': str(self.log),
                                              'PRINT_DIGEST': self.digest, 'REGISTRY_TOKEN': TOKEN,
                                              'RUN_URL': 'https://example.invalid/run/1'})
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_matching_existing_no_crane(self):
        self.registry.manifest_state.return_value = self.present
        record = p.publish(self.work, self.registry)
        self.assertEqual(record['outcome'], 'verified-existing')
        self.assertFalse(self.log.exists())

    def test_different_existing_no_crane(self):
        self.registry.manifest_state.return_value = ('present', ('sha256:' + 'f' * 64, p.MANIFEST, b''))
        with self.assertRaises(p.CheckFailed):
            p.publish(self.work, self.registry)
        self.assertFalse(self.log.exists())
        self.assertFalse((self.work / 'publication.json').exists())

    def test_pre_push_race_no_push(self):
        self.registry.manifest_state.side_effect = [self.absent, self.present]
        with self.assertRaisesRegex(p.CheckFailed, 'pre-push'):
            p.publish(self.work, self.registry)
        calls = [json.loads(line) for line in self.log.read_text().splitlines()]
        self.assertEqual([c['argv'][0] for c in calls], ['auth'])
        self.assertFalse((self.work / 'publication.json').exists())

    def test_crane_digest_mismatch_no_record(self):
        self.registry.manifest_state.return_value = self.absent
        with mock.patch.dict(os.environ, {'PRINT_DIGEST': 'sha256:' + 'f' * 64}):
            with self.assertRaisesRegex(p.CheckFailed, 'crane printed digest'):
                p.publish(self.work, self.registry)
        self.assertFalse((self.work / 'publication.json').exists())

    def test_readback_mismatch_no_record(self):
        self.registry.manifest_state.side_effect = [self.absent, self.absent, ('present', ('sha256:' + 'f' * 64, p.MANIFEST, b''))]
        with self.assertRaisesRegex(p.CheckFailed, 'another writer'):
            p.publish(self.work, self.registry)
        self.assertFalse((self.work / 'publication.json').exists())

    def test_push_exact_tag_and_secret_only_stdin(self):
        self.registry.manifest_state.side_effect = [self.absent, self.absent, self.present, self.present]
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            record = p.publish(self.work, self.registry)
        self.assertEqual(record['outcome'], 'pushed')
        calls = [json.loads(line) for line in self.log.read_text().splitlines()]
        self.assertEqual(calls[0]['stdin'], TOKEN + '\n')
        for call in calls:
            self.assertNotIn(TOKEN, json.dumps(call['argv']))
            self.assertFalse(call['secret_env'])
            self.assertFalse(Path(call['config']).exists())
        self.assertEqual(calls[1]['argv'], ['push', '--insecure', str(self.work / 'push-layout'), '127.0.0.1:5100/kentonium3/vikunja:' + TAG])
        self.assertNotIn(TOKEN, (self.work / 'publication.json').read_text() + stdout.getvalue() + stderr.getvalue())
        index = p.read_json(self.work / 'push-layout/index.json')
        self.assertEqual(index['manifests'], [self.image.descriptor])
        for path in (self.work / 'push-layout/blobs/sha256').iterdir():
            self.assertEqual(p.file_sha(path), path.name)

    def test_archive_changed_after_prepare_no_registry_request(self):
        Path(self.prepared['archive']).write_bytes(b'changed')
        with self.assertRaisesRegex(p.CheckFailed, 'archive SHA256'):
            p.publish(self.work, self.registry)
        self.registry.manifest_state.assert_not_called()

    def test_registry_error_no_crane(self):
        self.registry.manifest_state.side_effect = p.Unavailable('no access to the package')
        with self.assertRaises(p.Unavailable):
            p.publish(self.work, self.registry)
        self.assertFalse(self.log.exists())


class RunCommandTests(unittest.TestCase):
    def test_failure_includes_only_last_300_stderr_characters(self):
        stderr = 'omitted-prefix' + 'x' * 290 + 'pull error'
        with mock.patch.object(p.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, '', stderr)):
            with self.assertRaises(p.CheckFailed) as error:
                p.run_command(['docker', 'pull', 'image'])
        self.assertTrue(str(error.exception).endswith(stderr[-300:]))
        self.assertNotIn('omitted-prefix', str(error.exception))

    def test_crane_and_login_failures_remain_redacted(self):
        for argv in (['crane', 'push', TOKEN], [os.environ.get('CRANE', 'crane'), 'push', TOKEN],
                     ['docker', 'login', '-u', TOKEN]):
            with self.subTest(argv=argv), mock.patch.object(
                    p.subprocess, 'run', return_value=subprocess.CompletedProcess(argv, 1, '', TOKEN)):
                with self.assertRaises(p.CheckFailed) as error:
                    p.run_command(argv, input_text=TOKEN)
                self.assertNotIn(TOKEN, str(error.exception))
                self.assertEqual(error.exception.stderr, '')


class VerifyTests(unittest.TestCase):
    setUp = PublishTests.setUp

    def verify_case(self, local=None, mutation=None, argv_change=None, stale=False,
                    inspect_error=None, observed=None, expected=None):
        self.registry.manifest_state.return_value = self.present
        p.publish(self.work, self.registry)
        out = self.root / 'startup'
        pinned = self.registry.host + '/' + p.IMAGE + '@' + self.digest
        tagged = self.registry.host + '/' + p.IMAGE + ':' + TAG
        argv = ['startup', '--image', '{image}', '--out', str(out), '--expected', '{config}']
        if argv_change:
            argv = argv_change(argv)
        if stale:
            out.mkdir()
            p.write_json(out / 'startup-check.json', {'result': 'PASS'})
        pulls = []

        def inspect(command, **kwargs):
            self.assertEqual(command[:3], ['docker', 'image', 'inspect'])
            ref = command[3]
            existing = local.get(ref) if isinstance(local, dict) else local
            value = (observed or self.digest) if ref in pulls else existing
            if inspect_error:
                return subprocess.CompletedProcess(command, 1, '', inspect_error)
            return subprocess.CompletedProcess(command, 0 if value else 1, value or '',
                                               '' if value else 'Error response from daemon: No such image: ' + ref)

        def run(command, env):
            self.assertNotIn('REGISTRY_TOKEN', env)
            self.assertNotEqual(command[:3], ['docker', 'image', 'rm'])
            if command[:2] == ['docker', 'pull']:
                pulls.append(command[2])
            if command[0] == 'startup':
                self.assertIn(pinned, command)
                self.assertIn('--expect-config-digest', command)
                out.mkdir(exist_ok=True)
                evidence = dict(result='PASS', failed=0, passed=1, version=TAG,
                                image_ref=pinned, image_config_digest=self.image.identity['config_digest'])
                evidence.update(mutation or {})
                p.write_json(out / 'startup-check.json', evidence)
            return ''

        with mock.patch.object(p, 'registry_for', return_value=self.registry), mock.patch.object(
                p.subprocess, 'run', side_effect=inspect), mock.patch.object(p, 'run_command', side_effect=run) as calls:
            if expected:
                with self.assertRaises(expected):
                    p.verify(self.work / 'publication.json', json.dumps(argv), '127.0.0.1:5100')
            else:
                result = p.verify(self.work / 'publication.json', json.dumps(argv), '127.0.0.1:5100')
                self.assertEqual(result['result'], 'PASS')
                self.verification_result = result
        return pulls, [call.args[0] for call in calls.call_args_list], tagged, pinned

    def test_anonymous_pulls_and_startup(self):
        pulls, calls, tagged, pinned = self.verify_case()
        self.assertEqual(pulls, [tagged, pinned])
        self.assertEqual(self.verification_result['pulled_refs'], [tagged, pinned])
        self.assertEqual(self.verification_result['note'],
                         'verify does not remove images; remove pulled_refs deliberately if unwanted')

    def test_existing_same_image_is_preserved(self):
        for image_id in (self.digest, self.image.identity['config_digest']):
            with self.subTest(image_id=image_id):
                pulls, calls, tagged, pinned = self.verify_case(local=image_id)
                self.assertEqual(pulls, [tagged, pinned])
                self.assertEqual(self.verification_result['pulled_refs'], [])
                self.assertFalse(any(c[:3] == ['docker', 'image', 'rm'] for c in calls))
                shutil.rmtree(self.root / 'startup')

    def test_new_refs_are_reported_and_no_refs_are_removed(self):
        tagged = self.registry.host + '/' + p.IMAGE + ':' + TAG
        pinned = self.registry.host + '/' + p.IMAGE + '@' + self.digest
        for preserved, created in ((tagged, pinned), (pinned, tagged)):
            with self.subTest(preserved=preserved):
                _, calls, _, _ = self.verify_case(local={preserved: self.image.identity['config_digest']})
                self.assertFalse(any(c[:3] == ['docker', 'image', 'rm'] for c in calls))
                self.assertEqual(self.verification_result['pulled_refs'], [created])
                shutil.rmtree(self.root / 'startup')

    def test_existing_conflict_refused_before_pull(self):
        pulls, calls, _, _ = self.verify_case(local='sha256:' + 'f'*64, expected=p.UsageError)
        self.assertEqual(pulls, [])
        self.assertEqual(calls, [])

    def test_inspect_error_is_not_absence(self):
        pulls, calls, _, _ = self.verify_case(inspect_error='permission denied', expected=p.UsageError)
        self.assertEqual(pulls, [])
        self.assertEqual(calls, [])

    def test_missing_image_placeholder(self):
        pulls, calls, _, _ = self.verify_case(argv_change=lambda argv: [v.replace('{image}', 'old:image') for v in argv], expected=p.UsageError)
        self.assertEqual(calls, [])

    def test_missing_out(self):
        _, calls, _, _ = self.verify_case(argv_change=lambda argv: argv[:3], expected=p.UsageError)
        self.assertEqual(calls, [])

    def test_stale_output_refused(self):
        _, calls, _, _ = self.verify_case(stale=True, expected=p.UsageError)
        self.assertEqual(calls, [])

    def test_startup_evidence_rejected(self):
        for mutation in ({'result': 'FAIL'}, {'image_ref': 'wrong:image'}, {'version': 'old'},
                         {'failed': 1}, {'passed': 0}, {'image_config_digest': 'sha256:' + 'f'*64}):
            with self.subTest(mutation=mutation):
                _, calls, _, pinned = self.verify_case(mutation=mutation, expected=p.CheckFailed)
                self.assertFalse(any(c[:3] == ['docker', 'image', 'rm'] for c in calls))
                shutil.rmtree(self.root / 'startup')

    def test_independent_image_identity_required(self):
        _, calls, _, _ = self.verify_case(observed='sha256:' + 'f'*64, expected=p.CheckFailed)
        self.assertFalse(any(c[0] == 'startup' for c in calls))



# This reader recognizes the indentation and scalar subset used by the workflow.
def yaml_subset(text):
    root = {}
    stack = [(-1, root)]
    lines = text.splitlines()
    i = 0
    while i < len(lines):
        line = lines[i]
        i += 1
        if not line.strip() or line.lstrip().startswith('#'):
            continue
        indent = len(line) - len(line.lstrip())
        while stack[-1][0] >= indent:
            stack.pop()
        parent = stack[-1][1]
        key, value = line.strip().split(':', 1)
        if key.startswith('- '):
            # Step lists are represented by their stable name in this subset.
            require_key = key == '- name'
            if not require_key:
                raise ValueError('unsupported sequence')
            value = value.strip()
            steps = parent
            steps[value] = {}
            stack.append((indent, steps[value]))
            continue
        value = value.strip()
        if value == '|':
            block = []
            while i < len(lines) and (not lines[i].strip() or len(lines[i]) - len(lines[i].lstrip()) > indent):
                block.append(lines[i])
                i += 1
            parent[key] = '\n'.join(block)
        elif value:
            parent[key] = value
        else:
            parent[key] = {}
            stack.append((indent, parent[key]))
    return root


class WorkflowTests(unittest.TestCase):
    def test_structure_permissions_inputs_actions_and_crane_pin(self):
        path = Path(__file__).parents[1] / 'workflows/publish-rrule-image.yml'
        text = path.read_text()
        workflow = yaml_subset(text)
        self.assertEqual(set(workflow['on']), {'workflow_dispatch'})
        self.assertEqual(set(workflow['on']['workflow_dispatch']['inputs']), {'tag', 'qualification_sha256'})
        self.assertEqual(workflow['permissions'], {'contents': 'read'})
        self.assertEqual(workflow['concurrency'], {'group': 'rrule-ghcr-publish', 'cancel-in-progress': 'false'})
        job = workflow['jobs']['publish']
        self.assertEqual(job['if'], "github.repository == 'kentonium3/vikunja' && github.ref == 'refs/heads/main'")
        self.assertEqual(job['permissions'], {'contents': 'read', 'packages': 'write'})
        self.assertEqual(job['runs-on'], 'ubuntu-latest')
        self.assertEqual(job['timeout-minutes'], '15')
        steps = job['steps']
        self.assertEqual(list(steps), ['Checkout', 'Prepare', 'Install crane', 'Publish', 'Store publication'])
        self.assertEqual(steps['Checkout']['with']['persist-credentials'], 'false')
        for name, step in steps.items():
            if 'uses' in step:
                self.assertRegex(step['uses'], r'@([0-9a-f]{40}) # v[0-9]')
            self.assertNotIn('${{ inputs.', step.get('run', ''))
            if name != 'Publish':
                self.assertNotIn('secrets.GITHUB_TOKEN', json.dumps(step))
                self.assertNotIn('REGISTRY_TOKEN', json.dumps(step))
        self.assertEqual(steps['Publish']['env']['REGISTRY_TOKEN'], '${{ secrets.GITHUB_TOKEN }}')
        install = steps['Install crane']['run']
        self.assertIn('set -euo pipefail', install)
        self.assertIn('https://github.com/google/go-containerregistry/releases/download/v0.22.1/go-containerregistry_Linux_x86_64.tar.gz', install)
        self.assertIn('0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0', install)
        self.assertIn('sha256sum -c -', install)
        self.assertIn('"$RUNNER_TEMP/bin" crane', install)


@unittest.skipUnless(os.environ.get('CRANE') and shutil.which('docker'), 'requires Docker and CRANE; offline tests do not probe Docker')
class LocalRegistryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        result = subprocess.run(['docker', 'info'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if result.returncode:
            raise unittest.SkipTest('Docker unavailable')
        cls.temp = tempfile.TemporaryDirectory()
        cls.root = Path(cls.temp.name)
        cls.container = None
        cls.pulled = []
        try:
            cls.container = subprocess.check_output(['docker', 'run', '-d', '--rm', '-p', '127.0.0.1::5000',
                'registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373'], text=True).strip()
            port = subprocess.check_output(['docker', 'port', cls.container, '5000/tcp'], text=True).strip().rsplit(':', 1)[1]
            cls.host = '127.0.0.1:' + port
            for _ in range(100):
                try:
                    status, _, _ = p.Registry('http://' + cls.host).raw('http://' + cls.host + '/v2/')
                    if status == 200:
                        break
                    time.sleep(0.05)
                except p.Unavailable:
                    time.sleep(0.05)
            cls.bundle = Bundle(cls.root)
            external = os.environ.get('RRULE_IMAGE_TEST_ARCHIVE')
            if external:
                archive = Path(external)
            else:
                context = cls.root / 'context'
                context.mkdir()
                (context / 'vikunja').write_bytes(b'synthetic registry test')
                (context / 'Dockerfile').write_text('FROM scratch\nCOPY vikunja /app/vikunja/vikunja\nUSER 1000\nENTRYPOINT ["/app/vikunja/vikunja"]\n')
                cls.build_ref = 'rrule-image-test:' + cls.container[:12]
                subprocess.run(['docker', 'build', '--platform', 'linux/amd64', '-t', cls.build_ref, str(context)], check=True, stdout=subprocess.DEVNULL)
                cls.pulled.append(cls.build_ref)
                archive = cls.root / 'built.tar'
                subprocess.run(['docker', 'save', '-o', str(archive), cls.build_ref], check=True)
            cls.image = p.Archive(archive)
            cls.archive = archive
        except Exception:
            cls.tearDownClass()
            raise

    @classmethod
    def tearDownClass(cls):
        for ref in cls.pulled:
            subprocess.run(['docker', 'image', 'rm', '-f', ref], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if cls.container:
            subprocess.run(['docker', 'rm', '-f', cls.container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        cls.temp.cleanup()

    def test_first_rerun_conflict_and_anonymous_verify_preserves_digest(self):
        work = self.root / 'integration'
        work.mkdir()
        self.bundle.prepare()
        prepared = p.read_json(self.root / 'work/prepared.json')
        prepared.update(archive=str(self.archive), archive_sha256=p.file_sha(self.archive), identity=self.image.identity, descriptor=self.image.descriptor)
        p.write_json(work / 'prepared.json', prepared)
        env = {'REGISTRY': self.host, 'REGISTRY_USER': '', 'REGISTRY_TOKEN': ''}
        with mock.patch.dict(os.environ, env):
            first = p.publish(work)
            self.assertEqual(first['outcome'], 'pushed')
            self.assertEqual(first['manifest_digest'], self.image.identity['platform_manifest_digest'])
            tagged = self.host + '/' + p.IMAGE + ':' + TAG
            pinned = self.host + '/' + p.IMAGE + '@' + first['manifest_digest']
            self.pulled.extend([tagged, pinned])
            subprocess.run(['docker', 'pull', pinned], check=True)
            subprocess.run(['docker', 'image', 'inspect', pinned], check=True, stdout=subprocess.DEVNULL)
            absent = subprocess.run(['docker', 'image', 'inspect', tagged], capture_output=True, text=True)
            self.assertNotEqual(absent.returncode, 0)
            self.assertIn('No such image:', absent.stderr)
            with mock.patch.object(p, 'run_command', side_effect=AssertionError('rerun must not invoke crane')):
                self.assertEqual(p.publish(work)['outcome'], 'verified-existing')
            out = self.root / 'verify-startup'
            script = ('import json, pathlib, sys; p=pathlib.Path(sys.argv[sys.argv.index("--out")+1]); '
                      'p.mkdir(); (p/"startup-check.json").write_text(json.dumps(dict(result="PASS", '
                      'failed=0, passed=1, version="' + TAG + '", image_ref=sys.argv[1], image_config_digest=sys.argv[2])))')
            argv = ['python3', '-I', '-B', '-c', script, '{image}', '{config}', '--out', str(out)]
            result = p.verify(work / 'publication.json', json.dumps(argv), self.host)
            self.assertEqual(result['result'], 'PASS')
            self.assertEqual(result['pulled_refs'], [tagged])
            subprocess.run(['docker', 'image', 'inspect', pinned], check=True, stdout=subprocess.DEVNULL)
            other_path = self.root / 'different.tar'
            other_path.write_bytes(tar_bytes(image_files(binary=b'different')))
            other = p.Archive(other_path)
            layout = self.root / 'other-layout'
            other.layout(layout)
            p.run_command([os.environ['CRANE'], 'push', '--insecure', str(layout), self.host + '/' + p.IMAGE + ':' + TAG])
            with mock.patch.object(p, 'run_command', side_effect=AssertionError('conflict must not push')):
                with self.assertRaises(p.CheckFailed):
                    p.publish(work)
            self.assertFalse((work / 'publication.json').exists())


if __name__ == '__main__':
    unittest.main(verbosity=2)
