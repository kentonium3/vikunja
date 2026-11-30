import type {Response} from '@playwright/test'
import {test, expect} from '../../support/fixtures'
import {ProjectFactory} from '../../factories/project'
import {TaskFactory} from '../../factories/task'
import {TaskRelationFactory} from '../../factories/task_relation'
import {UserFactory} from '../../factories/user'
import {createDefaultViews} from '../project/prepareProjects'
import {clickTaskAction} from '../../support/taskDetail'

test('multiline quick-add persists child-anchored hierarchy and leaves an independent row flat', async ({authenticatedPage: page, apiContext, userToken}) => {
	await ProjectFactory.create(1, {id: 23, title: 'Quick-add readers', identifier: 'QAD'})
	await createDefaultViews(23)
	const writes: Response[] = []
	page.on('response', response => {
		if (response.request().method() === 'POST' && /\/api\/v2\/tasks\/\d+\/relations$/.test(new URL(response.url()).pathname)) writes.push(response)
	})
	await page.goto('/projects/23/1')
	await page.locator('.task-add textarea').fill('Reader parent\n  Reader child\n    Reader grandchild\nReader independent')
	await page.locator('.task-add textarea').press('Enter')
	await expect.poll(() => writes.length).toBe(2)
	for (const response of writes) {
		expect(response.ok(), await response.text()).toBe(true)
	}
	const writtenRelations = await Promise.all(writes.map(async response => {
		const {task_id, other_task_id, relation_kind} = await response.json()
		return {path: new URL(response.url()).pathname, task_id, other_task_id, relation_kind}
	}))
	await page.reload()
	const headers = {Authorization: `Bearer ${userToken}`}
	const list = await apiContext.get('/api/v2/projects/23/tasks', {headers})
	expect(list.ok()).toBe(true)
	const {items} = await list.json()
	const parent = items.find(task => task.title === 'Reader parent')
	const child = items.find(task => task.title === 'Reader child')
	const grandchild = items.find(task => task.title === 'Reader grandchild')
	const independent = items.find(task => task.title === 'Reader independent')
	expect(items).toHaveLength(4)
	for (const [base, target] of [[child, parent], [grandchild, child]]) {
		expect(writtenRelations).toContainEqual({
			path: `/api/v2/tasks/${base.id}/relations`, task_id: base.id, other_task_id: target.id, relation_kind: 'parenttask',
		})
		expect(base.related_tasks.parenttask.map(task => task.id)).toEqual([target.id])
		// Named grouped-read positive control on the same quick-add fixture.
		expect(base.relations.hierarchy).toContainEqual({other_task_id: target.id, relation_kind: 'parenttask', role: 'parent'})
		await expect(page.locator(`[data-task-id="${base.id}"] > .single-task .task-link`)).toHaveText(base.title)
		await expect(page.locator(`.subtask-nested[data-task-id="${base.id}"]`)).toHaveCount(1)
	}
	expect(parent.related_tasks.subtask.map(task => task.id)).toEqual([child.id])
	expect(child.related_tasks.subtask.map(task => task.id)).toEqual([grandchild.id])
	expect(Object.values(independent.relations).flat()).toEqual([])
	await expect(page.locator(`.subtask-nested[data-task-id="${independent.id}"]`)).toHaveCount(0)
	await expect(page.locator(`[data-task-id="${independent.id}"] .task-link`)).toHaveText(independent.title)
	expect(parent.identifier).toBe(`QAD-${parent.index}`)
	const byIndex = await apiContext.get(`/api/v2/projects/23/tasks/by-index/${parent.index}`, {headers})
	expect(byIndex.ok()).toBe(true)
	expect((await byIndex.json()).id).toBe(parent.id)
})

test('UI-created hierarchy appears as a nested row after reload', async ({authenticatedPage: page, apiContext, userToken}) => {
	await ProjectFactory.create(1, {id: 1, title: 'Nested readers'})
	await createDefaultViews(1)
	await TaskFactory.create(1, {id: 19, title: 'Visible parent'})
	await TaskFactory.create(1, {id: 73, title: 'Nested child'}, false)
	await page.goto('/tasks/73')
	await clickTaskAction(page, 'Add relation')
	const hierarchy = page.locator('.task-relations').getByRole('region', {name: 'Hierarchy', exact: true})
	await hierarchy.getByRole('button', {name: 'Add parent', exact: true}).click()
	await page.locator('.task-relations .multiselect input').pressSequentially('Visible parent')
	await page.locator('.task-relations .search-result-button:not(.is-create-option)').filter({hasText: 'Visible parent'}).click()
	const write = page.waitForResponse(response => response.request().method() === 'POST' && response.url().endsWith('/api/v2/tasks/73/relations'))
	await page.locator('.task-relations').getByRole('button', {name: 'Add a New Task Relation', exact: true}).click()
	expect((await write).ok()).toBe(true)
	await expect(hierarchy).toContainText('Visible parent')
	await page.goto('/projects/1/1')
	await page.reload()
	await expect(page.locator('.subtask-nested .task-link').filter({hasText: 'Nested child'})).toHaveCount(1)
	const read = await apiContext.get('/api/v2/tasks/19', {headers: {Authorization: `Bearer ${userToken}`}})
	expect(read.ok()).toBe(true)
	const parent = await read.json()
	expect(parent.related_tasks.subtask.map(task => task.id)).toEqual([73])
	expect(parent.relations.hierarchy).toContainEqual({other_task_id: 73, relation_kind: 'subtask', role: 'child'})
})

test('search breadcrumbs retain every readable parent and omit a hidden parent beside readable controls', async ({authenticatedPage: page, apiContext, userToken}) => {
	await ProjectFactory.create(1, {id: 1, title: 'Readers'})
	await createDefaultViews(1)
	await ProjectFactory.create(1, {id: 2, title: 'Readable cross-project'}, false)
	const [other] = await UserFactory.create(1, {id: 2}, false)
	await ProjectFactory.create(1, {id: 3, title: 'Private', owner_id: other.id}, false)
	await TaskFactory.create(1, {id: 42, title: 'Reader child'})
	await TaskFactory.create(1, {id: 91, title: 'Reader standalone'}, false)
	for (const [id, title, project_id] of [[7, 'First visible parent', 1], [8, 'Second visible parent', 1], [9, 'Cross-project parent', 2]] as const) {
		await TaskFactory.create(1, {id, title, project_id}, false)
		const write = await apiContext.post('/api/v2/tasks/42/relations', {
			headers: {Authorization: `Bearer ${userToken}`}, data: {other_task_id: id, relation_kind: 'parenttask'},
		})
		expect(write.ok(), await write.text()).toBe(true)
	}
	await TaskFactory.create(1, {id: 77, title: 'Secret parent', project_id: 3, created_by_id: other.id}, false)
	// Dedicated historical visibility setup: the current user cannot author a link to this target.
	await TaskRelationFactory.create(1, {id: 900, task_id: 42, other_task_id: 77, relation_kind: 'parenttask'}, false)
	const read = await apiContext.get('/api/v2/tasks/42', {headers: {Authorization: `Bearer ${userToken}`}})
	expect(read.ok()).toBe(true)
	const child = await read.json()
	// Named grouped-read positive control and visibility ratchet use identical IDs.
	expect(child.relations.hierarchy.map(ref => ref.other_task_id)).toEqual([7, 8, 9])
	expect(child.related_tasks.parenttask.map(task => task.id).sort((a, b) => a - b)).toEqual([7, 8, 9])
	await page.goto('/projects/1/1')
	await page.reload()
	await page.getByRole('button', {name: 'Open the search/quick action bar'}).click()
	// QuickActions starts task search on keyup; fill() only updates the project results.
	await page.locator('.quick-actions .action-input input').pressSequentially('Reader')
	const result = page.locator('.quick-actions .result-item-button').filter({hasText: 'Reader child'})
	await expect(result).toBeVisible()
	const breadcrumbs = result.locator('.parent-tasks')
	for (const title of ['First visible parent', 'Second visible parent', 'Cross-project parent']) {
		await expect(breadcrumbs).toContainText(title)
	}
	await expect(breadcrumbs).not.toContainText('Secret parent')
	const independent = page.locator('.quick-actions .result-item-button').filter({hasText: 'Reader standalone'})
	await expect(independent).toBeVisible()
	await expect(independent.locator('.parent-tasks')).toHaveCount(0)
})
