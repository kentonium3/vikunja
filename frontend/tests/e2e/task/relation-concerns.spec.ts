import {readFileSync} from 'node:fs'
import type {Page, APIRequestContext, Locator} from '@playwright/test'
import {test, expect} from '../../support/fixtures'
import {clickTaskAction} from '../../support/taskDetail'
import {ProjectFactory} from '../../factories/project'
import {TaskFactory} from '../../factories/task'
import {TaskRelationFactory} from '../../factories/task_relation'
import {UserFactory} from '../../factories/user'
import {UserProjectFactory} from '../../factories/users_project'
import {createDefaultViews} from '../project/prepareProjects'
import {login} from '../../support/authenticateUser'

// Expected wire semantics come from the registry fixture, never a second kind map.
const descriptors = JSON.parse(readFileSync(new URL('../../../../pkg/models/testdata/task_relation_descriptors.json', import.meta.url), 'utf8')) as {
	kind: string, inverse: string, concern: string, role: string, strength?: string, offered_in_picker: boolean
}[]
const names = {hierarchy: 'Hierarchy', dependency: 'Dependencies', duplication: 'Duplication', lineage: 'Lineage', association: 'Association'}
const actionNames = {parent: 'Add parent', child: 'Add child', prerequisite: 'Add prerequisite', dependant: 'Add dependant', predecessor: 'Add prerequisite', successor: 'Add dependant', canonical: 'Duplicate of', duplicate: 'Has duplicate', related: 'Related'}
const region = (page: Page, name: string) => page.locator('.task-relations').getByRole('region', {name, exact: true})

async function seedPair() {
	await ProjectFactory.create(1, {id: 1, title: 'Relations', identifier: 'REL'})
	await createDefaultViews(1)
	await TaskFactory.create(1, {id: 42, project_id: 1, title: 'Current child', index: 42})
	await TaskFactory.create(1, {id: 7, project_id: 1, title: 'Readable target', index: 7}, false)
}
async function readTask(api: APIRequestContext, token: string, id: number) {
	const response = await api.get(`/api/v2/tasks/${id}?expand=relation_state`, {headers: {Authorization: `Bearer ${token}`}})
	expect(response.ok()).toBe(true)
	return response.json()
}
async function chooseTarget(page: Page) {
	const input = page.locator('.task-relations .multiselect input')
	await input.pressSequentially('Readable target')
	const result = page.locator('.task-relations .search-result-button:not(.is-create-option)').filter({hasText: 'Readable target'})
	await expect(result).toContainText('REL-7')
	await input.press('ArrowDown')
	await input.press('Enter')
}

async function submitRelation(page: Page, form: Locator, taskID: number) {
	const saved = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname === `/api/v2/tasks/${taskID}/relations`)
	await form.getByRole('button', {name: 'Add a New Task Relation', exact: true}).click()
	const response = await saved
	expect(response.ok()).toBe(true)
	return response.json()
}
async function deleteRelation(page: Page, taskID: number, kind: string, otherTaskID: number, exact = false) {
	const deleted = page.waitForResponse(r => r.request().method() === 'DELETE' && new URL(r.url()).pathname === `/api/v2/tasks/${taskID}/relations/${kind}/${otherTaskID}`)
	await page.getByRole('dialog', {name: 'Delete Task Relation', exact}).getByRole('button', {name: 'Do it!'}).click()
	expect((await deleted).ok()).toBe(true)
}

test.describe('Concern controls: stored direction and permissions', () => {
	test('keeps relation search results clickable after deleting a parent through the dialog', async ({authenticatedPage: page, apiContext, userToken}) => {
		await page.setViewportSize({width: 1280, height: 720})
		// Use API-created projects and tasks with default views/bucket and no identifier.
		const headers = {Authorization: `Bearer ${userToken}`}
		const projectResponse = await apiContext.post('/api/v2/projects', {headers, data: {title: 'Picker occlusion'}})
		expect(projectResponse.ok()).toBe(true)
		const project = await projectResponse.json()
		const createTask = async (title: string) => {
			const response = await apiContext.post(`/api/v2/projects/${project.id}/tasks`, {headers, data: {title}})
			expect(response.ok()).toBe(true)
			return response.json()
		}
		const current = await createTask('picker-0000000000000000-current')
		await page.goto(`/tasks/${current.id}`)
		const showMenu = page.getByRole('button', {name: 'Show the menu', exact: true})
		if (await showMenu.isVisible()) await showMenu.click()
		await expect(page.getByRole('button', {name: 'Hide the menu', exact: true})).toHaveAttribute('aria-expanded', 'true')
		await clickTaskAction(page, 'Add relation')

		// Keep both iterations on the same page, including deletion and its closing
		// dialog. Reloading, waiting for dialog dismissal, keyboard selection, or
		// manually scrolling here would change the sequence in the failing trace.
		for (const [action, kind, role] of [
			['Add parent', 'parenttask', 'parent'],
			['Add child', 'subtask', 'child'],
		]) {
			const target = await createTask(`picker-0000000000000000-${kind}`)
			const hierarchy = region(page, 'Hierarchy')
			await expect(hierarchy).toBeVisible()
			await hierarchy.getByRole('button', {name: action, exact: true}).click()
			const form = page.getByRole('group', {name: 'New Task Relation', exact: true})
			const input = form.getByRole('combobox', {name: 'Type search for a task to add as related…', exact: true})
			await input.fill(target.title)
			await input.press('End') // Multiselect searches on keyup.
			const option = page.getByRole('option').filter({hasText: target.title})
				.filter({hasText: target.identifier || `#${target.index}`})
			// Use a normal click, including on the first iteration; never force it.
			await option.click({timeout: 10_000})
			expect(await submitRelation(page, form, current.id)).toMatchObject({task_id: current.id, other_task_id: target.id, relation_kind: kind})
			await expect(hierarchy.getByRole('link').filter({hasText: target.title})).toBeVisible()
			expect((await readTask(apiContext, userToken, current.id)).relations.hierarchy)
				.toContainEqual({other_task_id: target.id, relation_kind: kind, role})

			const row = hierarchy.getByRole('listitem').filter({has: page.getByRole('link').filter({hasText: target.title})})
			await row.getByRole('button', {name: 'Delete Task Relation', exact: true}).click()
			await deleteRelation(page, current.id, kind, target.id, true)
			await expect(hierarchy.getByRole('link').filter({hasText: target.title})).toHaveCount(0)
			const remaining = await apiContext.get(`/api/v2/tasks/${current.id}`, {headers})
			expect(remaining.ok()).toBe(true)
			expect((await remaining.json()).relations.hierarchy).toEqual([])
		}
	})

	for (const descriptor of descriptors.filter(d => d.offered_in_picker)) {
		test(`creates ${descriptor.concern}/${descriptor.role}/${descriptor.strength ?? 'none'} and deletes stored ${descriptor.kind}`, async ({authenticatedPage: page, apiContext, userToken}) => {
			await seedPair()
			await page.goto('/tasks/42')
			await clickTaskAction(page, 'Add relation')
			const section = region(page, names[descriptor.concern])
			await expect(section).toBeVisible()
			await section.getByRole('button', {name: actionNames[descriptor.role], exact: true}).click()
			if (descriptor.strength) {
				await page.locator('.task-relations').getByRole('radio', {name: descriptor.strength === 'hard' ? 'Hard' : 'Soft', exact: true}).check()
			}
			await chooseTarget(page)
			expect(await submitRelation(page, page.locator('.task-relations'), 42)).toMatchObject({task_id: 42, relation_kind: descriptor.kind, other_task_id: 7})
			await expect(section.getByRole('link').filter({hasText: 'Readable target'})).toBeVisible()
			const stored = await readTask(apiContext, userToken, 42)
			expect(stored.relations[descriptor.concern]).toContainEqual(expect.objectContaining({other_task_id: 7, relation_kind: descriptor.kind, role: descriptor.role}))
			const inverse = await readTask(apiContext, userToken, 7)
			expect(inverse.relations[descriptor.concern]).toContainEqual(expect.objectContaining({other_task_id: 42, relation_kind: descriptor.inverse}))

			await section.getByRole('button', {name: 'Delete task relation'}).click()
			await deleteRelation(page, 42, descriptor.kind, 7)
			await expect(section.getByRole('link').filter({hasText: 'Readable target'})).toHaveCount(0)
			await page.reload()
			expect((await readTask(apiContext, userToken, 42)).relations[descriptor.concern]).toHaveLength(0)
			expect((await readTask(apiContext, userToken, 7)).relations[descriptor.concern]).toHaveLength(0)
		})
	}

	test('shows all parents, lineage history/Delete and unknown labels beside a writable positive control', async ({authenticatedPage: page, apiContext, userToken}) => {
		await seedPair()
		await TaskFactory.create(1, {id: 8, title: 'Second parent', project_id: 1}, false)
		// Exceptional historic kinds enter through the existing test-only seeder.
		await TaskRelationFactory.seed('task_relations', [
			{task_id: 42, other_task_id: 7, relation_kind: 'parenttask', created_by_id: 1},
			{task_id: 42, other_task_id: 8, relation_kind: 'parenttask', created_by_id: 1},
			{task_id: 42, other_task_id: 7, relation_kind: 'copiedfrom', created_by_id: 1},
			{task_id: 7, other_task_id: 42, relation_kind: 'copiedto', created_by_id: 1},
			{task_id: 42, other_task_id: 8, relation_kind: 'future-kind', created_by_id: 1},
		].map((relation, index) => ({...TaskRelationFactory.factory(), ...relation, id: index + 1})))
		await page.goto('/tasks/42')
		await expect(region(page, 'Hierarchy').getByRole('link')).toHaveCount(2)
		await expect(region(page, 'Hierarchy')).toContainText('Second parent')
		const lineage = region(page, 'Lineage')
		await expect(lineage).toContainText('Readable target')
		await expect(lineage.getByRole('button', {name: /Add|Create/})).toHaveCount(0)
		await expect(region(page, 'Association')).toContainText('Unclassified relation')
		await expect(region(page, 'Association')).toContainText('future-kind')
		await expect(region(page, 'Association').getByRole('button', {name: 'Related', exact: true})).toBeEnabled()
		await expect(region(page, 'Association').getByRole('button', {name: 'Delete task relation'})).toHaveCount(0)
		await lineage.getByRole('button', {name: 'Delete task relation'}).click()
		await deleteRelation(page, 42, 'copiedfrom', 7)
		expect((await readTask(apiContext, userToken, 42)).relations.lineage).toEqual([])
		await page.reload()
		await expect(region(page, 'Hierarchy').getByRole('link')).toHaveCount(2)
	})

	test('writable base can add a read-only target; read-only base exposes no effective write', async ({authenticatedPage: page, currentUser, apiContext, userToken}) => {
		await seedPair()
		const [owner] = await UserFactory.create(1, {id: 2}, false)
		await ProjectFactory.create(1, {id: 2, title: 'Read only', owner_id: owner.id}, false)
		await createDefaultViews(2, 5)
		await UserProjectFactory.create(1, {project_id: 2, user_id: currentUser.id, permission: 0})
		await TaskFactory.create(1, {id: 9, title: 'Read only parent', project_id: 2, created_by_id: owner.id}, false)
		await page.goto('/tasks/42')
		await clickTaskAction(page, 'Add relation')
		const addParent = region(page, 'Hierarchy').getByRole('button', {name: 'Add parent', exact: true})
		await expect(addParent).toBeVisible()
		await addParent.click()
		await page.locator('.task-relations .multiselect input').pressSequentially('Read only parent')
		await page.locator('.task-relations .search-result-button:not(.is-create-option)').filter({hasText: 'Read only parent'}).click()
		await submitRelation(page, page.locator('.task-relations'), 42)
		expect((await readTask(apiContext, userToken, 42)).relations.hierarchy).toContainEqual(expect.objectContaining({other_task_id: 9, role: 'parent'}))
		await page.goto('/tasks/9')
		await expect(region(page, 'Hierarchy')).toContainText('Current child')
		await expect(page.locator('.task-relations').getByRole('button', {name: /Add parent|Add child|Delete task relation/})).toHaveCount(0)
	})
})

for (const saved of ['parenttask', 'blocked', 'follows', 'duplicates', 'copiedfrom', 'copiedto']) {
	test(`saved ${saved} translates picker default without rewriting settings`, async ({page, apiContext}) => {
		const [user] = await UserFactory.create(1, {frontend_settings: JSON.stringify({default_task_relation_type: saved})})
		await seedPair()
		const {token} = await login(page, apiContext, user)
		await page.goto('/user/settings/general')
		const defaultSelect = page.getByRole('combobox', {name: 'Default task relation type', exact: true})
		await expect(defaultSelect).toHaveValue(saved)
		await expect(defaultSelect.locator('option[value="duplicateof"]')).toHaveCount(1)
		await page.goto('/tasks/42')
		await clickTaskAction(page, 'Add relation')
		const expected = descriptors.find(d => d.kind === saved)!
		const effective = expected.offered_in_picker ? expected : descriptors.find(d => d.kind === 'related')!
		await expect(region(page, names[effective.concern])).toBeVisible()
		// Submit without changing the role/strength: actual wire kind proves default translation.
		await chooseTarget(page)
		expect(await submitRelation(page, page.locator('.task-relations'), 42)).toMatchObject({task_id: 42, other_task_id: 7, relation_kind: effective.kind})
		const settings = await apiContext.get('user', {headers: {Authorization: `Bearer ${token}`}})
		expect(settings.ok()).toBe(true)
		expect((await settings.json()).settings.frontend_settings.default_task_relation_type).toBe(saved)
	})
}
