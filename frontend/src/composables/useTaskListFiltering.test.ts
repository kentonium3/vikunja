import {describe, it, expect, vi} from 'vitest'
import {shallowMount, flushPromises} from '@vue/test-utils'
import {createPinia} from 'pinia'
import {createI18n} from 'vue-i18n'
import {QueryClient, VueQueryPlugin} from '@tanstack/vue-query'
import {relationChoices} from '@/helpers/relationChoices'
import en from '@/i18n/lang/en.json'
import {shouldShowTaskInListView} from './useTaskListFiltering'
import {normalizeTask} from '@/client/queries/tasks'

describe('shouldShowTaskInListView', () => {
	it('should hide subtasks when parent is in the same project', () => {
		const parentTask = normalizeTask({
			id: 1,
			title: 'Parent Task',
			project_id: 100,
			related_tasks: {},
		})

		const subtask = normalizeTask({
			id: 2,
			title: 'Subtask',
			project_id: 100,
			related_tasks: {
				parenttask: [{
					id: 1,
					title: 'Parent Task',
					project_id: 100,
				}],
			},
		})

		const allTasks = [parentTask, subtask]

		expect(shouldShowTaskInListView(parentTask, allTasks)).toBe(true)
		expect(shouldShowTaskInListView(subtask, allTasks)).toBe(false)
	})

	it('should show subtasks when parent is in a different project', () => {
		const parentTask = normalizeTask({
			id: 1,
			title: 'Parent Task in Project A',
			project_id: 100,
		})

		const subtask = normalizeTask({
			id: 2,
			title: 'Subtask in Project B',
			project_id: 200,
			related_tasks: {
				parenttask: [{
					id: 1,
					title: 'Parent Task in Project A',
					project_id: 100,
				}],
			},
		})

		// In Project B's view, we only see the subtask
		const tasksInProjectB = [subtask]

		expect(shouldShowTaskInListView(subtask, tasksInProjectB)).toBe(true)
	})

	it.each([
		['no related tasks', {}],
		['undefined related tasks', undefined],
		['an empty parenttask array', {parenttask: []}],
	])('should show a task with %s', (_case, related_tasks) => {
		const task = normalizeTask({
			id: 1,
			title: 'Regular Task',
			project_id: 100,
			related_tasks,
		})

		expect(shouldShowTaskInListView(task, [task])).toBe(true)
	})

	it('should handle multiple levels of nesting within same project', () => {
		const grandparent = normalizeTask({
			id: 1,
			title: 'Grandparent',
			project_id: 100,
			related_tasks: {},
		})

		const parent = normalizeTask({
			id: 2,
			title: 'Parent',
			project_id: 100,
			related_tasks: {
				parenttask: [{id: 1, title: 'Grandparent', project_id: 100}],
			},
		})

		const child = normalizeTask({
			id: 3,
			title: 'Child',
			project_id: 100,
			related_tasks: {
				parenttask: [{id: 2, title: 'Parent', project_id: 100}],
			},
		})

		const allTasks = [grandparent, parent, child]

		expect(shouldShowTaskInListView(grandparent, allTasks)).toBe(true)
		expect(shouldShowTaskInListView(parent, allTasks)).toBe(false)
		expect(shouldShowTaskInListView(child, allTasks)).toBe(false)
	})

	it('should show task if it has multiple parents and none are in view', () => {
		const subtask = normalizeTask({
			id: 3,
			title: 'Subtask with multiple parents',
			project_id: 300,
			related_tasks: {
				parenttask: [
					{id: 1, title: 'Parent 1', project_id: 100},
					{id: 2, title: 'Parent 2', project_id: 200},
				],
			},
		})

		// In Project 300's view, neither parent is present
		const tasksInProject300 = [subtask]

		expect(shouldShowTaskInListView(subtask, tasksInProject300)).toBe(true)
	})

	it('should hide task if it has multiple parents and at least one is in view', () => {
		const parent1 = normalizeTask({
			id: 1,
			title: 'Parent 1',
			project_id: 100,
		})

		const parent2 = normalizeTask({
			id: 2,
			title: 'Parent 2',
			project_id: 100,
		})

		const subtask = normalizeTask({
			id: 3,
			title: 'Subtask with multiple parents',
			project_id: 100,
			related_tasks: {
				parenttask: [
					{id: 1, title: 'Parent 1', project_id: 100},
					{id: 2, title: 'Parent 2', project_id: 100},
				],
			},
		})

		const allTasks = [parent1, parent2, subtask]

		expect(shouldShowTaskInListView(subtask, allTasks)).toBe(false)
	})

})

it('uses result membership rather than project identity, with a typed parent control', () => {
	const parent = normalizeTask({id: 19, project_id: 200})
	const child = normalizeTask({id: 73, project_id: 100, related_tasks: {parenttask: [{id: 999}, parent]}})
	expect(shouldShowTaskInListView(child, [child])).toBe(true)
	expect(shouldShowTaskInListView(child, [child, parent])).toBe(false)
	expect(shouldShowTaskInListView(parent, [child, parent])).toBe(true)
	expect(relationChoices.parenttask).toMatchObject({concern: 'hierarchy', role: 'parent', offered_in_picker: true})
})

const sdk = vi.hoisted(() => ({tasksBulkCreate: vi.fn(), tasksRelationsCreate: vi.fn()}))
vi.mock('@/client/generated', () => sdk)
vi.mock('@/message', () => ({error: vi.fn(), success: vi.fn()}))
vi.mock('vue-router', async importOriginal => ({
	...(await importOriginal<typeof import('vue-router')>()),
	useRouter: () => ({currentRoute: {value: {params: {projectId: '23'}}}}),
}))
import AddTask from '@/components/tasks/AddTask.vue'

// E2E proves persistence; only a unit probe can distinguish the typed authority
// from a handwritten constant with the same wire string. Return a distinct valid kind.
it('multiline quick-add uses the typed parent choice and preserves child URL/parent target', async () => {
	const descriptor = Object.getOwnPropertyDescriptor(relationChoices.parenttask, 'kind')!
	const chosenKind = 'related' as const
	const readKind = vi.fn(() => chosenKind)
	Object.defineProperty(relationChoices.parenttask, 'kind', {configurable: true, enumerable: true, get: readKind})
	const client = new QueryClient({defaultOptions: {queries: {retry: false}, mutations: {retry: false}}})
	sdk.tasksBulkCreate.mockResolvedValue({data: {tasks: [
		{id: 19, title: 'Parent', project_id: 23}, {id: 73, title: 'Child', project_id: 23},
	]}})
	sdk.tasksRelationsCreate.mockResolvedValue({data: {task_id: 73, other_task_id: 19, relation_kind: chosenKind}})
	const wrapper = shallowMount(AddTask, {global: {
		plugins: [createPinia(), createI18n({legacy: false, locale: 'en', messages: {en}}), [VueQueryPlugin, {queryClient: client}]],
		stubs: {Icon: true, QuickAddMagic: true, XButton: true}, directives: {focus: {}},
	}})
	try {
		await wrapper.get('textarea').setValue('Parent\n  Child')
		await wrapper.get('textarea').trigger('keydown', {key: 'Enter'})
		await flushPromises()
		// Preserved-direction positive control: exercise the real mutation/SDK boundary.
		expect(sdk.tasksBulkCreate).toHaveBeenCalledWith(expect.objectContaining({body: expect.objectContaining({tasks: [
			expect.objectContaining({title: 'Parent', project_id: 23}), expect.objectContaining({title: 'Child', project_id: 23}),
		]})}))
		expect(sdk.tasksRelationsCreate).toHaveBeenCalledWith({path: {task: 73}, body: {other_task_id: 19, relation_kind: chosenKind}})
		expect(wrapper.emitted('tasksAdded')?.[0]?.[0]).toEqual(expect.arrayContaining([expect.objectContaining({id: 19}), expect.objectContaining({id: 73})]))
		expect(readKind).toHaveBeenCalled()
	} finally {
		wrapper.unmount()
		client.clear()
		Object.defineProperty(relationChoices.parenttask, 'kind', descriptor)
	}
})
