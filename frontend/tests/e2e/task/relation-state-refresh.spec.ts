import type {Page, Response} from '@playwright/test'
import {test, expect} from '../../support/fixtures'
import {ProjectFactory} from '../../factories/project'
import {TaskFactory} from '../../factories/task'
import {TaskRelationFactory} from '../../factories/task_relation'
import {BucketFactory} from '../../factories/bucket'
import {TaskBucketFactory} from '../../factories/task_buckets'
import {createDefaultViews} from '../project/prepareProjects'

const path = (url: string) => new URL(url).pathname
function projected(url: string) {
	return new URL(url).searchParams.getAll('expand').flatMap(value => value.split(',')).includes('relation_state')
}
function detailResponse(id: number) {
	return (r: Response) => r.request().method() === 'GET' && path(r.url()) === `/api/v2/tasks/${id}` && projected(r.url())
}
function state(page: Page) {
	return page.locator('.task-view').filter({has: page.locator('h1').filter({hasText: 'Active dependant'})})
		.getByRole('status', {name: 'Relation state', exact: true})
}
async function expectState(page: Page, count: number, blocked: boolean) {
	await expect(state(page)).toHaveText(blocked ? `Blocked by ${count} ${count === 1 ? 'task' : 'tasks'}` : 'Not blocked')
}
async function seed(done = false) {
	await ProjectFactory.create(1, {id: 1, title: 'Refresh project'})
	await createDefaultViews(1)
	await BucketFactory.create(1, {id: 1, project_view_id: 4, title: 'Work'})
	await TaskFactory.create(1, {id: 1, title: 'Bucket-only prerequisite', project_id: 1, done})
	await TaskFactory.create(1, {id: 2, title: 'Active dependant', project_id: 1}, false)
	await TaskBucketFactory.create(2, {task_id: i => i, bucket_id: 1, project_view_id: 4})
	await TaskRelationFactory.seed('task_relations', [
		{task_id: 1, other_task_id: 2, relation_kind: 'blocking', created_by_id: 1},
		{task_id: 2, other_task_id: 1, relation_kind: 'blocked', created_by_id: 1},
	].map((relation, index) => ({...TaskRelationFactory.factory(), ...relation, id: index + 1})))
}

for (const done of [true, false]) {
	test(`active dependant refreshes from a bucket-only prerequisite: Kanban ${done ? 'done' : 'reopen'}`, async ({authenticatedPage: page, apiContext, userToken}) => {
		await seed(!done)
		const events: string[] = []
		page.on('request', r => {
			if (/\/api\/v2\/tasks\/[12]$/.test(path(r.url()))) events.push(`${r.method()} ${path(r.url())}${projected(r.url()) ? ' projected' : ''}`)
		})
		await page.goto('/projects/1/4')
		const initial = page.waitForResponse(r => r.request().method() === 'GET' && path(r.url()) === '/api/v2/tasks/2')
		await page.locator('.kanban .task[data-task-id="2"]').click()
		const initialResponse = await initial
		expect(projected(initialResponse.url())).toBe(true)
		await expectState(page, done ? 1 : 0, done)
		// Fresh page + no blocker detail GET proves the blocker has only been loaded in buckets.
		expect(events.filter(e => e.startsWith('GET /api/v2/tasks/1'))).toEqual([])

		let release!: () => void
		let entered!: () => void
		const gate = new Promise<void>(resolve => { release = resolve })
		const discovery = new Promise<void>(resolve => { entered = resolve })
		await page.route('**/api/v2/tasks/1*', async route => {
			if (route.request().method() !== 'GET' || path(route.request().url()) !== '/api/v2/tasks/1') return route.continue()
			entered()
			await gate
			await route.continue()
		})
		const blockerRead = page.waitForResponse(r => r.request().method() === 'GET' && path(r.url()) === '/api/v2/tasks/1')
		const refreshed = page.waitForResponse(detailResponse(2))
		try {
			// The modal scrim blocks physical board clicks. Dispatch the real card's Ctrl-click
			// handler while keeping dependant detail mounted; this is DOM integration, not layout QA.
			await page.locator('.kanban .task[data-task-id="1"]').dispatchEvent('click', {ctrlKey: true, bubbles: true})
			await discovery
			expect(events.filter(e => e.startsWith('PATCH /api/v2/tasks/1'))).toEqual([])
		} finally { release() }
		expect(await (await blockerRead).json()).toMatchObject({relations: {dependency: [expect.objectContaining({other_task_id: 2, role: 'dependant', strength: 'hard'})]}})
		const response = await refreshed
		expect(response.ok()).toBe(true)
		const returned = await response.json()
		expect(returned).toMatchObject({blocking_count: done ? 0 : 1, is_blocked: !done})
		await expectState(page, returned.blocking_count, returned.is_blocked)
		// Freshness is proven above with no reload/navigation after mutation.
		const discoverIndex = events.findIndex(e => e.startsWith('GET /api/v2/tasks/1'))
		const writeIndex = events.indexOf('PATCH /api/v2/tasks/1')
		expect(discoverIndex).toBeGreaterThan(-1)
		expect(writeIndex).toBeGreaterThan(discoverIndex)
		expect(events.lastIndexOf('GET /api/v2/tasks/2 projected')).toBeGreaterThan(writeIndex)
		await page.reload()
		await expectState(page, done ? 0 : 1, !done)
		const stored = await apiContext.get('/api/v2/tasks/1', {headers: {Authorization: `Bearer ${userToken}`}})
		expect((await stored.json()).done).toBe(done)
	})
}

test('task-detail deletion retains dependant IDs through removal; Undo discovers restored links after fetched-during-trash', async ({authenticatedPage: page}) => {
	await seed()
	const events: string[] = []
	page.on('request', r => {
		if (/\/api\/v2\/tasks\/[12](\/restore)?$/.test(path(r.url()))) events.push(`${r.method()} ${path(r.url())}${projected(r.url()) ? ' projected' : ''}`)
	})
	await page.goto('/tasks/2')
	await expectState(page, 1, true)
	await page.locator('.task-relations a').filter({hasText: 'Bucket-only prerequisite'}).click()
	// RelatedTasks opens a nested modal with the dependant detail retained as its backdrop.
	await expect(page.locator('.task-view').filter({has: page.locator('h1').filter({hasText: 'Active dependant'})})).toHaveCount(1)

	// Deletion navigates automatically after settlement. Capture the DOM state at that
	// boundary so reload/navigation cannot supply the freshness evidence.
	await page.evaluate(() => {
		const observations: {url: string, text: string}[] = []
		Object.assign(window, {relationStateObservations: observations})
		const observer = new MutationObserver(() => {
			for (const view of document.querySelectorAll('.task-view')) {
				if (!view.querySelector('h1')?.textContent?.includes('Active dependant')) continue
				const status = view.querySelector('[role="status"][aria-label="Relation state"]')
				if (status && status.getClientRects().length > 0 && getComputedStyle(status).visibility !== 'hidden') observations.push({url: location.pathname, text: status.textContent ?? ''})
			}
		})
		observer.observe(document.body, {subtree: true, childList: true, characterData: true})
	})
	const deleteStart = events.length
	const preparedBlocker = page.waitForResponse(r => r.request().method() === 'GET' && path(r.url()) === '/api/v2/tasks/1')
	const deleted = page.waitForResponse(r => r.request().method() === 'DELETE' && path(r.url()) === '/api/v2/tasks/1')
	const refreshed = page.waitForResponse(detailResponse(2))
	const blockerModal = page.locator('.task-view-container.is-modal')
	await blockerModal.locator('[data-cy="taskDetail.moreActions"]').click()
	await blockerModal.locator('.task-actions-menu').getByRole('button', {name: 'Delete', exact: true}).click()
	expect((await deleted).ok()).toBe(true)
	expect(await (await preparedBlocker).json()).toMatchObject({relations: {dependency: [expect.objectContaining({other_task_id: 2, role: 'dependant', strength: 'hard'})]}})
	const afterDelete = await refreshed
	expect(await afterDelete.json()).toMatchObject({blocking_count: 0, is_blocked: false})
	await expect.poll(() => page.evaluate(() => (window as unknown as {relationStateObservations: {url: string, text: string}[]}).relationStateObservations
		.some(o => o.url === '/tasks/1' && o.text.trim() === 'Not blocked'))).toBe(true)
	const deleteIndex = events.indexOf('DELETE /api/v2/tasks/1')
	expect(events.slice(deleteStart, deleteIndex).some(e => e.startsWith('GET /api/v2/tasks/1'))).toBe(true)
	// The dependant GET occurs after DELETE removed the blocker from client caches.
	expect(events.lastIndexOf('GET /api/v2/tasks/2 projected')).toBeGreaterThan(deleteIndex)

	await expect(page).toHaveURL(/\/projects\/1/)
	// Reopen the dependant fetched during trash by deletion settlement; its links cannot discover restoration.
	await page.getByRole('link', {name: /Active dependant/}).first().click()
	await expectState(page, 0, false)
	const restoreStart = events.length
	const restored = page.waitForResponse(r => r.request().method() === 'POST' && path(r.url()) === '/api/v2/tasks/1/restore')
	const restoredBlocker = page.waitForResponse(r => r.request().method() === 'GET' && path(r.url()) === '/api/v2/tasks/1')
	const restoreRefresh = page.waitForResponse(detailResponse(2))
	await page.locator('.global-notification').filter({hasText: 'moved to the trash'}).getByRole('button', {name: 'Undo'}).click()
	expect((await restored).ok()).toBe(true)
	expect(await (await restoredBlocker).json()).toMatchObject({relations: {dependency: [expect.objectContaining({other_task_id: 2, role: 'dependant', strength: 'hard'})]}})
	const response = await restoreRefresh
	expect(await response.json()).toMatchObject({blocking_count: 1, is_blocked: true})
	await expectState(page, 1, true)
	const restoreEvents = events.slice(restoreStart)
	expect(restoreEvents.findIndex(e => e.startsWith('GET /api/v2/tasks/1'))).toBeGreaterThan(restoreEvents.indexOf('POST /api/v2/tasks/1/restore'))
	expect(restoreEvents.lastIndexOf('GET /api/v2/tasks/2 projected')).toBeGreaterThan(restoreEvents.findIndex(e => e.startsWith('GET /api/v2/tasks/1')))
})
