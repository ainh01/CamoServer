import json
import re
import unittest
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from playwright.sync_api import expect, sync_playwright

WEB = Path(__file__).resolve().parents[1] / 'internal/httpapi/web'

def luminance(rgb):
    channels = [int(c) / 255 for c in re.findall(r'\d+', rgb)]
    linear = [c / 12.92 if c <= .04045 else ((c + .055) / 1.055) ** 2.4 for c in channels]
    return sum(a * b for a, b in zip(linear, (.2126, .7152, .0722)))

class Dashboard(unittest.TestCase):
    def setUp(self):
        driver = sync_playwright().start()
        self.addCleanup(driver.stop)
        browser = driver.chromium.launch()
        self.addCleanup(browser.close)
        self.page = browser.new_page(color_scheme='dark', viewport={'width': 360, 'height': 800})
        self.failed = False
        self.bulk_requests = []
        self.google_requests = []
        self.phase3_requests = []
        self.phase3_export = False
        self.phase3_paused = False
        self.phase3_total = 2
        self.phase3_clean_requests = 0
        self.clean_requests = 0
        self.cancel_all_requests = 0
        self.phase3_queue_requests = []
        self.phase3_delayed_route = None
        self.phase3_delayed_id = ''
        self.download_links = [
            {'slot': 'runner', 'download_url': 'https://gofile.io/d/44IXD8VD',
             'docs_url': 'https://vtask.fun/bRkhfy', 'updated_at': '2026-12-20T18:00:00Z'},
            {'slot': 'bypass', 'download_url': 'https://gofile.io/d/VHpGm3ng',
             'docs_url': 'https://vtask.fun/HZcE03', 'updated_at': '2026-12-20T18:00:00Z'},
        ]
        self.page.route('**/*', self.respond)
        self.page.add_init_script('window.setInterval = () => 0;')
        self.page.goto('http://dashboard.test/')
        self.page.wait_for_function('state.lastLoaded > 0 && !state.busy', timeout=3000)

    def test_phase3_runner_sort_order(self):
        order = self.page.evaluate('''() => sortPhase3Runners([
            {id: 'off-ready', connected: false, state: 'ready', name: 'May 1'},
            {id: 'on-maint', connected: true, state: 'maintenance', name: 'May 0'},
            {id: 'on-ready-z', connected: true, state: 'ready', name: 'May 10'},
            {id: 'on-ready-a', connected: true, state: 'ready', name: 'May 2'},
            {id: 'on-ready-b', connected: true, state: 'ready', name: 'May 9'},
        ]).map((runner) => runner.id)''')
        self.assertEqual(order, ['on-ready-a', 'on-ready-b', 'on-ready-z', 'on-maint', 'off-ready'])

    def respond(self, route):
        parsed = urlparse(route.request.url)
        path = parsed.path.removeprefix('/')
        query = parse_qs(parsed.query)
        if path in ('', 'app.css', 'app.js', 'phase3.css', 'phase3.js'):
            route.fulfill(path=WEB / (path or 'index.html'))
        elif path == 'api/v3/summary':
            route.fulfill(status=200, json={'queued': 1, 'assigned': 0, 'running': 1, 'succeeded': 2, 'failed': 0, 'canceled': 0})
        elif path == 'api/v3/queue':
            route.fulfill(status=200, json={'paused': self.phase3_paused})
        elif path in ('api/v3/queue/pause', 'api/v3/queue/resume'):
            self.phase3_queue_requests.append(path)
            self.phase3_paused = path.endswith('/pause')
            route.fulfill(status=200, json={'paused': self.phase3_paused})
        elif path == 'api/v3/runners':
            route.fulfill(status=200, json={'items': [
                {'id': '44444444-4444-4444-4444-444444444444', 'name': 'p3-machine', 'connected': True,
                 'slot_limit': 4, 'active_slots': 1, 'cpu_percent': 12, 'memory_percent': 34,
                 'last_seen_at': '2026-12-20T18:00:00Z'},
            ]})
        elif path == 'api/v3/jobs':
            if route.request.method == 'POST':
                route.fulfill(status=201, json={'inserted': 2, 'duplicates': 1, 'invalid': 0, 'errors': []})
            else:
                self.phase3_requests.append(query)
                route.fulfill(status=200, json={'total': self.phase3_total, 'items': [
                    {'id': '55555555-5555-5555-5555-555555555555', 'state': 'running',
                     'roblox_username': 'p3-user', 'runner_id': '44444444-4444-4444-4444-444444444444',
                     'attempt_number': 1, 'max_attempts': 3, 'error_message': '',
                     'created_at': '2026-12-20T18:00:00Z', 'finished_at': None},
                    {'id': '77777777-7777-7777-7777-777777777777', 'state': 'queued',
                     'roblox_username': 'second-user', 'attempt_number': 0, 'max_attempts': 3,
                     'error_message': '', 'created_at': '2026-12-20T17:00:00Z', 'finished_at': None},
                ]})
        elif path == 'api/v3/jobs/copy-consistent':
            route.fulfill(status=201, json={'copied': 2})
        elif path == 'api/v3/jobs/clean-done':
            self.phase3_clean_requests += 1
            self.phase3_total = 0
            route.fulfill(status=200, json={'cleaned': 2})
        elif path == 'api/v1/jobs/clean-done':
            self.clean_requests += 1
            route.fulfill(status=200, json={'cleaned': 3})
        elif path == 'api/v1/jobs/cancel-all':
            self.cancel_all_requests += 1
            route.fulfill(status=200, json={'canceled': 2})
        elif path == 'api/v3/jobs/export':
            self.phase3_export = True
            route.fulfill(status=200, content_type='text/plain', body='p3-user:p3-pass:p3-cookie\n')
        elif path in ('api/v3/jobs/55555555-5555-5555-5555-555555555555',
                      'api/v3/jobs/77777777-7777-7777-7777-777777777777'):
            if self.phase3_delayed_id and self.phase3_delayed_id in path:
                self.phase3_delayed_route = route
                return
            second = path.endswith('77777777-7777-7777-7777-777777777777')
            route.fulfill(status=200, json={
                'id': '77777777-7777-7777-7777-777777777777' if second else '55555555-5555-5555-5555-555555555555',
                'state': 'queued' if second else 'running',
                'roblox_username': 'second-user' if second else 'p3-user',
                'runner_id': None if second else '44444444-4444-4444-4444-444444444444',
                'attempt_number': 0 if second else 1, 'max_attempts': 3,
                'error_message': '', 'created_at': '2026-12-20T18:00:00Z'})
        elif path in ('api/v3/jobs/55555555-5555-5555-5555-555555555555/events',
                      'api/v3/jobs/77777777-7777-7777-7777-777777777777/events'):
            items = [] if '77777777' in path else [
                {'id': 1, 'attempt_id': '66666666-6666-6666-6666-666666666666', 'level': 'info',
                 'phase': 'phase3', 'message': 'registered', 'created_at': '2026-12-20T18:00:01Z'},
            ]
            route.fulfill(status=200, json={'items': items})
        elif path == 'api/v1/roblox-accounts/bulk':
            self.bulk_requests.append(query)
            body = (
                'archived-user:matkhau:archived-cookie\n'
                if query.get('archived') == ['true']
                else 'box-user:matkhau:box-cookie\n'
            )
            route.fulfill(status=200, content_type='text/plain', body=body)
        elif path == 'api/v1/google-accounts/summary':
            route.fulfill(status=200, json={'total': 3, 'available': 2, 'phase1_ready': 1})
        elif path == 'api/v1/roblox-accounts/summary':
            route.fulfill(status=200, json={'total': 3, 'persistent': 2, 'harvested': 1, 'available': 1})
        elif path == 'api/v1/google-accounts':
            self.google_requests.append(query)
            if query.get('before') == ['older-token']:
                body = {
                    'items': [{'id': '33333333-3333-3333-3333-333333333333', 'email': 'older@example.test',
                               'state': 'phase1_ready', 'updated_at': '2026-12-20T17:00:00Z'}],
                    'next_cursor': '',
                }
            else:
                body = {
                    'items': [
                        {'id': '11111111-1111-1111-1111-111111111111', 'email': 'newer@example.test',
                         'state': 'available', 'updated_at': '2026-12-20T18:00:00Z'},
                        {'id': '22222222-2222-2222-2222-222222222222', 'email': 'second@example.test',
                         'state': 'phase1_ready', 'updated_at': '2026-12-20T17:30:00Z'},
                    ],
                    'next_cursor': 'older-token',
                }
            route.fulfill(status=200, json=body)
        elif path == 'api/v1/download-links':
            route.fulfill(status=200, json={'items': self.download_links})
        elif path.startswith('api/v1/download-links/'):
            slot = path.rsplit('/', 1)[-1]
            link = next(item for item in self.download_links if item['slot'] == slot)
            link.update(json.loads(route.request.post_data))
            link['updated_at'] = '2026-12-21T18:00:00Z'
            route.fulfill(status=200, json=link)
        elif path.startswith('api/'):
            route.fulfill(status=503 if self.failed else 200, json={'items': []})
        else:
            route.abort()

    def test_job_form_offers_batch_steps(self):
        page = self.page
        page.click('[data-page=jobs]')
        options = page.locator('#job-type option').evaluate_all('nodes => nodes.map(n => n.value)')
        self.assertEqual(options, ['phase1_phase2_harvest', 'phase1_phase2_phase3_harvest', 'phase3_harvest'])
        self.assertEqual(page.locator('#job-type').input_value(), 'phase1_phase2_phase3_harvest')
        self.assertEqual(page.locator('#job-count').input_value(), '1')
        page.fill('#job-count', '0')
        expect(page.locator('#job-submit')).to_be_disabled()
        page.fill('#job-count', '250')
        expect(page.locator('#job-submit')).to_be_enabled()
        page.select_option('#job-type', 'phase1_phase2_harvest')
        expect(page.locator('#job-birthday')).to_be_hidden()
        expect(page.locator('#job-hint')).to_contain_text('2 available')
        page.select_option('#job-type', 'phase3_harvest')
        expect(page.locator('#job-birthday')).to_be_visible()
        expect(page.locator('#job-hint')).to_contain_text('consistent Roblox accounts')
        expect(page.locator('#job-hint')).to_contain_text('1 available')

    def test_google_pagination(self):
        page = self.page
        expect(page.locator('#stat-google')).to_have_text('2')
        expect(page.locator('#stat-google-note')).to_contain_text('available of 3 total')
        page.click('[data-page=google]')
        expect(page.locator('#google-available-big')).to_have_text('2')
        expect(page.locator('#google-page-stats')).to_contain_text('3 total')
        expect(page.locator('#google-body')).to_contain_text('newer@example.test')
        expect(page.locator('#google-page-info')).to_contain_text('Page 1')
        self.assertTrue(any(q.get('limit') == ['100'] for q in self.google_requests))
        self.assertFalse(any(q.get('limit') == ['1000'] for q in self.google_requests))
        with page.expect_request(
            lambda request: '/api/v1/google-accounts' in request.url
            and parse_qs(urlparse(request.url).query).get('before') == ['older-token']
        ):
            page.click('#google-older')
        expect(page.locator('#google-body')).to_contain_text('older@example.test')
        expect(page.locator('#google-page-info')).to_contain_text('Page 2')
        page.click('#google-newer')
        expect(page.locator('#google-body')).to_contain_text('newer@example.test')
        expect(page.locator('#google-page-info')).to_contain_text('Page 1')

    def test_roblox_export_box(self):
        page = self.page
        page.click('[data-page=import]')
        self.assertEqual(page.locator('#roblox-import-state').input_value(), 'harvested')
        page.select_option('#roblox-import-state', 'persistent')
        self.assertEqual(self.bulk_requests, [])
        page.click('[data-page=roblox]')
        self.assertEqual(page.locator('#roblox-body').count(), 0)
        self.assertEqual(page.locator('#roblox-export-state').input_value(), 'harvested')
        expect(page.locator('#roblox-export-text')).to_have_value('box-user:matkhau:box-cookie\n')
        expect(page.locator('#roblox-export-msg')).to_contain_text('Loaded 1 row')
        self.assertEqual(page.locator('#roblox-archive-text').input_value(), '')
        self.assertFalse(any(q.get('archived') == ['true'] for q in self.bulk_requests))
        with page.expect_request(
            lambda request: '/api/v1/roblox-accounts/bulk' in request.url
            and parse_qs(urlparse(request.url).query).get('state') == ['persistent']
            and parse_qs(urlparse(request.url).query).get('archived') != ['true']
        ) as request_info:
            page.select_option('#roblox-export-state', 'persistent')
        self.assertEqual(parse_qs(urlparse(request_info.value.url).query).get('state'), ['persistent'])
        expect(page.locator('#roblox-export-msg')).to_contain_text('Loaded 1 row')
        self.assertIsNone(page.locator('#roblox-export-download').get_attribute('href'))
        with page.expect_download() as download_info:
            page.click('#roblox-export-download')
        download = download_info.value
        self.assertEqual(download.suggested_filename, 'roblox-accounts.txt')
        expect(page.locator('#roblox-export-msg')).to_contain_text('Downloaded 1 row')
        self.assertTrue(any(q.get('archive') == ['true'] and q.get('state') == ['persistent'] for q in self.bulk_requests))
        self.assertEqual(page.locator('#roblox-archive-text').input_value(), '')
        page.click('#roblox-archive-load')
        expect(page.locator('#roblox-archive-text')).to_have_value('archived-user:matkhau:archived-cookie\n')
        expect(page.locator('#roblox-archive-msg')).to_contain_text('Loaded 1 archived row')

    def test_phase3_tab(self):
        page = self.page
        page.click('[data-page=phase3]')
        expect(page.locator('#page-phase3')).to_be_visible()
        self.assertEqual(
            page.locator('#p3-stats .stat-label').evaluate_all('nodes => nodes.map(n => n.textContent)'),
            ['Queue', 'Succeeded', 'Failed'],
        )
        self.assertEqual(
            page.locator('#p3-stats .stat-value').evaluate_all('nodes => nodes.map(n => n.textContent)'),
            ['2', '2', '0'],
        )
        expect(page.locator('#p3-consistent')).to_contain_text('2')
        expect(page.locator('#p3-jobs-body')).to_contain_text('p3-user')
        expect(page.locator('#p3-jobs-body')).to_contain_text('1/3')
        expect(page.locator('#p3-jobs-body')).to_contain_text('p3-machine')
        expect(page.locator('#p3-runners-body')).to_contain_text('p3-machine')
        expect(page.locator('#p3-runners-body')).to_contain_text('Sẵn sàng')
        self.assertEqual(page.locator('#p3-text').count(), 0)
        self.assertEqual(page.locator('#p3-submit').count(), 0)
        self.assertTrue(any(q.get('limit') == ['100'] and q.get('offset') == ['0'] for q in self.phase3_requests))
        self.assertFalse(any(q.get('limit') == ['500'] for q in self.phase3_requests))
        with page.expect_request(
            lambda request: '/api/v3/jobs?' in request.url and 'state=failed' in request.url
        ):
            page.select_option('#p3-state', 'failed')
        expect(page.locator('#p3-jobs-body')).to_contain_text('p3-user')
        page.click('#p3-jobs-body button:has-text("Details")')
        expect(page.locator('#p3-detail')).to_contain_text('registered')
        page.fill('#p3-limit', '5')
        page.select_option('#p3-runner', '44444444-4444-4444-4444-444444444444')
        with page.expect_request(
            lambda request: request.url.endswith('/api/v3/jobs/copy-consistent') and request.method == 'POST'
        ) as request_info:
            page.click('#p3-copy')
        self.assertEqual(json.loads(request_info.value.post_data), {
            'max_attempts': 200, 'finish_acc': False,
            'runner_id': '44444444-4444-4444-4444-444444444444', 'limit': 5})
        expect(page.locator('#p3-msg')).to_contain_text('Copied 2')
        page.check('#p3-finish-acc')
        with page.expect_request(
            lambda request: request.url.endswith('/api/v3/jobs/copy-consistent') and request.method == 'POST'
        ) as request_info:
            page.click('#p3-copy')
        self.assertEqual(json.loads(request_info.value.post_data), {
            'max_attempts': 200, 'finish_acc': True,
            'runner_id': '44444444-4444-4444-4444-444444444444', 'limit': 5})
        page.click('#p3-pause')
        expect(page.locator('#p3-pause')).to_have_text('Resume queue')
        page.click('#p3-pause')
        expect(page.locator('#p3-pause')).to_have_text('Pause queue')
        self.assertEqual(self.phase3_queue_requests, ['api/v3/queue/pause', 'api/v3/queue/resume'])
        with page.expect_request(
            lambda request: request.url.endswith('/api/v3/jobs/clean-done') and request.method == 'POST'
        ):
            page.click('#p3-clean')
            page.click('#confirm-dialog-ok')
        expect(page.locator('#toast')).to_contain_text('Cleaned 2')
        self.assertEqual(self.phase3_clean_requests, 1)
        with page.expect_download() as download_info:
            page.click('#p3-export')
        self.assertEqual(download_info.value.suggested_filename, 'phase3-succeeded.txt')
        self.assertTrue(self.phase3_export)
        self.assertTrue(page.evaluate('document.documentElement.scrollWidth <= innerWidth'))

    def test_phase3_pagination(self):
        page = self.page
        self.phase3_total = 250
        page.click('[data-page=phase3]')
        expect(page.locator('#p3-page-info')).to_contain_text('1–100 of 250')
        expect(page.locator('#p3-page-prev')).to_be_disabled()
        expect(page.locator('#p3-page-next')).to_be_enabled()
        with page.expect_request(
            lambda request: '/api/v3/jobs?' in request.url
            and parse_qs(urlparse(request.url).query).get('offset') == ['100']
        ):
            page.click('#p3-page-next')
        expect(page.locator('#p3-page-info')).to_contain_text('101–200 of 250')
        expect(page.locator('#p3-page-prev')).to_be_enabled()
        page.click('#p3-page-prev')
        expect(page.locator('#p3-page-info')).to_contain_text('1–100 of 250')

    def test_phase3_detail_ignores_stale_response(self):
        page = self.page
        page.click('[data-page=phase3]')
        self.phase3_delayed_id = '55555555-5555-5555-5555-555555555555'
        with page.expect_request(lambda request: request.url.endswith('/api/v3/jobs/' + self.phase3_delayed_id)):
            page.locator('#p3-jobs-body button:has-text("Details")').nth(0).click()
        self.assertIsNotNone(self.phase3_delayed_route)
        page.locator('#p3-jobs-body button:has-text("Details")').nth(1).click()
        expect(page.locator('#p3-detail')).to_contain_text('second-user')
        self.phase3_delayed_route.fulfill(status=200, json={
            'id': self.phase3_delayed_id, 'state': 'running', 'roblox_username': 'p3-user',
            'attempt_number': 1, 'max_attempts': 3, 'error_message': '',
            'created_at': '2026-12-20T18:00:00Z'})
        expect(page.locator('#p3-detail')).to_contain_text('second-user')
        expect(page.locator('#p3-detail')).not_to_contain_text('p3-user')

    def test_download_tab(self):
        page = self.page
        page.click('[data-page=download]')
        expect(page.locator('#page-download')).to_be_visible()
        self.assertEqual(page.locator('.download-row').count(), 2)
        links = page.locator('.download-row a').evaluate_all(
            'nodes => nodes.map(node => [node.textContent, node.getAttribute("href"), node.target])'
        )
        self.assertEqual(links, [
            ['Download Runner', 'https://gofile.io/d/44IXD8VD', '_blank'],
            ['Hướng dẫn chạy runner', 'https://vtask.fun/bRkhfy', '_blank'],
            ['Download Bypass cookie', 'https://gofile.io/d/VHpGm3ng', '_blank'],
            ['Hướng dẫn sử dụng', 'https://vtask.fun/HZcE03', '_blank'],
        ])

        page.get_by_role('button', name='Edit Runner links').click()
        page.get_by_label('Download link').fill('https://example.test/runner-fixed.zip')
        page.get_by_label('Guide link').fill('https://example.test/runner-guide')
        with page.expect_request(
            lambda request: request.method == 'PUT'
            and request.url.endswith('/api/v1/download-links/runner')
        ) as request_info:
            page.get_by_role('button', name='Save links').click()
        self.assertEqual(json.loads(request_info.value.post_data), {
            'download_url': 'https://example.test/runner-fixed.zip',
            'docs_url': 'https://example.test/runner-guide',
        })
        expect(page.locator('#toast')).to_contain_text('Download links updated')
        expect(page.locator('.download-row').nth(0).locator('a').nth(0)).to_have_attribute(
            'href', 'https://example.test/runner-fixed.zip')
        expect(page.locator('.download-row').nth(0).locator('a').nth(1)).to_have_attribute(
            'href', 'https://example.test/runner-guide')

        page.get_by_role('button', name='Edit Bypass cookie links').click()
        page.get_by_label('Download link').fill('https://example.test/bypass.zip')
        page.get_by_label('Guide link').fill('https://example.test/bypass-guide')
        with page.expect_request(
            lambda request: request.method == 'PUT'
            and request.url.endswith('/api/v1/download-links/bypass')
        ):
            page.get_by_role('button', name='Save links').click()
        expect(page.locator('.download-row').nth(1).locator('a').nth(0)).to_have_attribute(
            'href', 'https://example.test/bypass.zip')
        expect(page.locator('.download-row').nth(1).locator('a').nth(1)).to_have_attribute(
            'href', 'https://example.test/bypass-guide')
        self.assertTrue(page.evaluate('document.documentElement.scrollWidth <= innerWidth'))

    def test_empty_google_accounts(self):
        page = self.page
        page.click('[data-page=google]')
        expect(page.locator('#page-google')).to_be_visible()
        with page.expect_request(
            lambda request: request.url.endswith('/api/v1/google-accounts/empty') and request.method == 'POST'
        ):
            page.click('#empty-google')
            page.click('#confirm-dialog-ok')
        expect(page.locator('#toast')).to_contain_text('Archived')

    def test_clean_jobs_uses_in_page_confirmation(self):
        page = self.page
        page.click('[data-page=jobs]')
        page.click('#clean-jobs')
        expect(page.locator('#confirm-dialog')).to_be_visible()
        page.click('#confirm-dialog-cancel')
        expect(page.locator('#confirm-dialog')).to_be_hidden()
        self.assertEqual(self.clean_requests, 0)
        with page.expect_request(
            lambda request: request.url.endswith('/api/v1/jobs/clean-done') and request.method == 'POST'
        ):
            page.click('#clean-jobs')
            page.click('#confirm-dialog-ok')
        expect(page.locator('#toast')).to_contain_text('Cleaned 3')
        self.assertEqual(self.clean_requests, 1)

    def test_cancel_all_jobs_uses_in_page_confirmation(self):
        page = self.page
        page.click('[data-page=jobs]')
        page.click('#cancel-all-jobs')
        expect(page.locator('#confirm-dialog')).to_be_visible()
        page.click('#confirm-dialog-cancel')
        expect(page.locator('#confirm-dialog')).to_be_hidden()
        self.assertEqual(self.cancel_all_requests, 0)
        with page.expect_request(
            lambda request: request.url.endswith('/api/v1/jobs/cancel-all') and request.method == 'POST'
        ):
            page.click('#cancel-all-jobs')
            page.click('#confirm-dialog-ok')
        expect(page.locator('#toast')).to_contain_text('Canceled 2 jobs')
        self.assertEqual(self.cancel_all_requests, 1)

    def test_failed_refresh(self):
        self.failed = True
        self.page.click('#refresh')
        self.page.wait_for_selector('#server-state.warn, #server-state.bad')
        self.assertNotEqual(self.page.inner_text('#toast'), 'Refreshed.')
        expect(self.page.locator('#server-state')).to_contain_text('Last updated')
        self.failed = False
        self.page.click('#refresh')
        expect(self.page.locator('#server-state.ok')).to_be_visible()

    def test_navigation(self):
        page = self.page
        page.click('[data-page=proxies]')
        expect(page).to_have_url(re.compile('#proxies$'), timeout=1500)
        page.reload()
        expect(page.locator('[aria-current=page]')).to_have_text('Proxies')
        page.go_back()
        expect(page.locator('#page-overview')).to_be_visible()
        page.go_forward()
        expect(page.locator('#page-proxies')).to_be_visible()
        self.assertTrue(page.evaluate('document.documentElement.scrollWidth <= innerWidth'))

    def test_responsive_overview(self):
        page = self.page
        for width in (320, 360, 390, 768, 900, 1920):
            with self.subTest(width=width):
                page.set_viewport_size({'width': width, 'height': 800})
                self.assertEqual(page.locator('.brand').bounding_box()['x'],
                                 page.locator('h1:visible').bounding_box()['x'])
                self.assertLess(page.locator('#stats').bounding_box()['y'], 350)
                self.assertTrue(page.evaluate('''() => {
                    const cards = [...document.querySelectorAll('.stat')];
                    const last = cards.at(-1);
                    return getComputedStyle(last).fontFamily === getComputedStyle(document.body).fontFamily
                        && last.getBoundingClientRect().right >= document.querySelector('#stats').getBoundingClientRect().right - 1
                        && document.documentElement.scrollWidth <= innerWidth;
                }'''))

    def test_control_boundaries(self):
        page = self.page
        page.click('[data-page=proxies]')
        self.assertTrue(page.locator('#proxy-bulk-duplicates').is_checked())
        for scheme in ('light', 'dark'):
            with self.subTest(scheme=scheme):
                page.emulate_media(color_scheme=scheme)
                colors = page.locator('.search:visible').evaluate('''node => {
                    const style = getComputedStyle(node);
                    return [style.borderColor, style.backgroundColor];
                }''')
                low, high = sorted(map(luminance, colors))
                self.assertGreaterEqual((high + .05) / (low + .05), 3)
                box = page.locator('#proxy-bulk-duplicates').bounding_box()
                self.assertEqual(box['width'], box['height'])

    def test_contrast(self):
        for scheme in ('light', 'dark'):
            self.page.emulate_media(color_scheme=scheme)
            for selector in ('.btn.primary', '.toast.bad'):
                with self.subTest(scheme=scheme, selector=selector):
                    colors = self.page.evaluate('''selector => {
                        const node = document.createElement('button');
                        node.className = selector.slice(1).replace('.', ' ');
                        document.body.append(node);
                        const style = getComputedStyle(node);
                        const colors = [style.color, style.backgroundColor];
                        node.remove();
                        return colors;
                    }''', selector)
                    low, high = sorted(map(luminance, colors))
                    self.assertGreaterEqual((high + .05) / (low + .05), 4.5)

if __name__ == '__main__':
    unittest.main()
