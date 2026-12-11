import {describe, it, expect, vi, beforeEach, afterEach} from 'vitest'
import {ref} from 'vue'
import {mount, shallowMount, flushPromises} from '@vue/test-utils'
import type {Directive} from 'vue'
import {createPinia, setActivePinia} from 'pinia'
import {createRouter, createMemoryHistory} from 'vue-router'
import {QueryClient, VueQueryPlugin} from '@tanstack/vue-query'

import type {Task as ITask, TaskRepeat} from '@/client/generated'
import type {TaskResponse} from '@/client/queries/tasks'
import {dueDateOf, recurrenceZone} from '@/helpers/rrule'
import {describeRepeatRule} from '@/helpers/rruleDescribe'

const sdk = vi.hoisted(() => ({
	patchTasksRead: vi.fn(),
}))

vi.mock('@/client/generated', () => sdk)
vi.mock('@/message', () => ({error: vi.fn(), success: vi.fn()}))
vi.mock('@/helpers/playPop', () => ({playPopSound: vi.fn()}))
vi.mock('@/composables/useProjects', () => ({useProjects: () => ({projects: {}})}))
vi.mock('@/composables/useCurrentProject', () => ({useCurrentProject: () => ({currentProject: {value: null}})}))
// frontend_settings is read by PriorityLabel when the subtask tests fully mount the row.
const auth = vi.hoisted(() => ({settings: {timezone: 'UTC', week_start: 1, frontend_settings: {}}}))
vi.mock('@/stores/auth', async importOriginal => ({
	...(await importOriginal<typeof import('@/stores/auth')>()),
	useAuthStore: () => auth,
}))

// Shows the key, its params and the plural count, so the tooltip can be compared exactly.
const t = vi.hoisted(() => (key: string, params?: Record<string, unknown>, plural?: number) =>
	`${key}|${JSON.stringify(params ?? {})}|${plural ?? ''}`)
vi.mock('vue-i18n', async importOriginal => ({
	...(await importOriginal<typeof import('vue-i18n')>()),
	useI18n: () => ({t, locale: {value: 'en'}}),
}))

import SingleTaskInProject from './SingleTaskInProject.vue'
import {useTaskSelection} from '@/composables/useTaskSelection'

const theTask = {id: 7, project_id: 1, title: 'Water the plants', done: true, is_favorite: false} as ITask

function deferred() {
	let resolve!: (value: unknown) => void
	const promise = new Promise(done => resolve = done)
	return {promise, resolve}
}

// Records the tooltip text where the test can read it, instead of rendering a floating tooltip.
const tooltip: Directive<HTMLElement, string> = {
	mounted: (el, {value}) => { el.dataset.tooltip = value ?? '' },
	updated: (el, {value}) => { el.dataset.tooltip = value ?? '' },
}

function createTestRouter() {
	return createRouter({
		history: createMemoryHistory(),
		routes: [
			{path: '/tasks/:id', name: 'task.detail', component: {render: () => null}},
			{path: '/projects/:projectId', name: 'project.index', component: {render: () => null}},
		],
	})
}

function globalOptions(router = createTestRouter()) {
	return {
		plugins: [
			createPinia(),
			router,
			[VueQueryPlugin, {queryClient: new QueryClient({defaultOptions: {queries: {retry: false}}})}],
		] as never[],
		directives: {tooltip},
		mocks: {$t: (key: string) => key},
		stubs: {TaskGlanceTooltip: true, CommentCount: true, ChecklistSummary: true, FancyCheckbox: true},
	}
}

function mountRow(row: ITask = theTask) {
	return shallowMount(SingleTaskInProject, {
		props: {theTask: row},
		global: globalOptions(),
	})
}

describe('SingleTaskInProject', () => {
	beforeEach(() => {
		setActivePinia(createPinia())
		sdk.patchTasksRead.mockReset()
	})

	it('shows the row as loading while marking it undone is in flight', async () => {
		const update = deferred()
		sdk.patchTasksRead.mockReturnValue(update.promise)
		const wrapper = mountRow()

		wrapper.getComponent({name: 'FancyCheckbox'}).vm.$emit('update:modelValue', false)
		await flushPromises()

		await vi.waitFor(() => expect(wrapper.get('.task').classes()).toContain('is-loading'))

		update.resolve({data: {...theTask, done: false}})
		await flushPromises()

		expect(wrapper.get('.task').classes()).not.toContain('is-loading')
	})

	it('shows the row as loading while favouring it is in flight', async () => {
		const favorite = deferred()
		sdk.patchTasksRead.mockReturnValue(favorite.promise)
		const wrapper = mountRow()

		await wrapper.get('.favorite').trigger('click')
		await flushPromises()

		expect(sdk.patchTasksRead).toHaveBeenCalledWith(expect.objectContaining({
			path: {task: 7},
			body: [expect.objectContaining({path: '/is_favorite', value: true})],
		}))
		await vi.waitFor(() => expect(wrapper.get('.task').classes()).toContain('is-loading'))

		favorite.resolve({data: {...theTask, is_favorite: true}})
		await flushPromises()

		expect(wrapper.get('.task').classes()).not.toContain('is-loading')
	})

	describe('selection clicks', () => {
		async function mountSelectable(selection: ReturnType<typeof useTaskSelection>) {
			const router = createTestRouter()
			await router.push('/projects/1')
			const global = globalOptions(router)
			const wrapper = mount(SingleTaskInProject, {
				props: {theTask, selection},
				global: {
					...global,
					stubs: {
						...global.stubs,
						TaskGlanceTooltip: {template: '<slot />'},
					},
				},
			})
			return {wrapper, router}
		}

		it('opens the task on a plain click', async () => {
			const selection = useTaskSelection(ref([theTask as TaskResponse]))
			const {wrapper, router} = await mountSelectable(selection)

			await wrapper.get('.task').trigger('click')
			await flushPromises()

			expect(selection.hasSelection.value).toBe(false)
			expect(router.currentRoute.value.name).toBe('task.detail')
		})

		it('opens the task on ctrl-click when the row is not selectable', async () => {
			const {wrapper, router} = await mountSelectable(useTaskSelection(ref([])))

			await wrapper.get('.task').trigger('click', {ctrlKey: true})
			await flushPromises()

			expect(router.currentRoute.value.name).toBe('task.detail')
		})
	})

	it('renders the nested subtasks it is given', () => {
		const task = (id: number) => ({
			id,
			project_id: 1,
			title: `Task ${id}`,
			done: false,
			is_favorite: false,
		}) as TaskResponse
		const wrapper = mount(SingleTaskInProject, {
			props: {
				theTask: task(1),
				subtasks: [
					{task: task(2), subtasks: [{task: task(3), subtasks: []}]},
					{task: task(4), subtasks: []},
				],
			},
			global: globalOptions(),
		})

		const idsOf = (selector: string) => wrapper.findAll(selector).map(el => Number(el.attributes('data-task-id')))
		expect(idsOf('[data-task-id]')).toEqual([1, 2, 3, 4])
		expect(idsOf('.subtask-nested .subtask-nested')).toEqual([3])
	})
})

describe('repeat tooltip in the task list', () => {
	const originalTZ = process.env.TZ
	// Fri Oct 20 2090, 23:30 UTC: already Saturday in Tokyo.
	const FRIDAY_LATE_UTC = '2090-10-20T23:30:00Z'

	beforeEach(() => {
		setActivePinia(createPinia())
		process.env.TZ = 'UTC'
	})

	afterEach(() => {
		process.env.TZ = originalTZ
	})

	function listTooltip(row: ITask): string {
		const wrapper = mountRow(row)
		const icon = wrapper.findAll('.project-task-icon').find(span => span.html().includes('history'))
		expect(icon, 'repeat icon').toBeDefined()
		return (icon!.element as HTMLElement).dataset.tooltip ?? ''
	}

	function detailSummary(row: ITask): string {
		return describeRepeatRule(row.repeat, {
			t,
			locale: 'en',
			weekStart: auth.settings.week_start,
			zone: recurrenceZone(auth.settings),
			dueDate: dueDateOf(row),
		})
	}

	it.each([
		['a weekday rule', {freq: 'weekly', by_day: ['mo', 'we', 'fr']}, 'UTC', 'weeklyOn|{"n":1,"days":"Monday, Wednesday, and Friday"}|1'],
		['an implicit weekday, read in the settings zone', {freq: 'weekly'}, 'UTC', 'weeklyOn|{"n":1,"days":"Friday"}|1'],
		['an implicit weekday that is a day later in the settings zone', {freq: 'weekly'}, 'Asia/Tokyo', 'weeklyOn|{"n":1,"days":"Saturday"}|1'],
		['a rule the server marks read-only', {freq: 'yearly', read_only: true}, 'UTC', 'locked|{}|'],
	] as [string, TaskRepeat, string, string][])('matches the task detail summary for %s', async (_name, repeat, zone, expected) => {
		auth.settings = {timezone: zone, week_start: 1, frontend_settings: {}}
		const row = {...theTask, done: false, repeat, due_date: FRIDAY_LATE_UTC} as ITask
		const listed = listTooltip(row)
		await flushPromises()
		expect(listed).toBe(`task.repeat.describe.${expected}`)
		expect(listed).toBe(detailSummary(row))
	})
})

// One overdue repeating row carries both sides of the upstream merge: upstream's overdue icon and
// dash-free due date (627ff3df5, e730665ee) and the RRULE repeat icon with its rule summary.
describe('an overdue repeating task in the list', () => {
	beforeEach(() => {
		setActivePinia(createPinia())
		auth.settings = {timezone: 'UTC', week_start: 1, frontend_settings: {}}
	})

	it('shows the overdue icon, the date without a dash and the repeat summary', async () => {
		const row = {
			...theTask,
			done: false,
			due_date: '2020-01-03T09:00:00Z',
			repeat: {freq: 'weekly', by_day: ['fr']},
		} as ITask
		const wrapper = mount(SingleTaskInProject, {
			props: {theTask: row},
			global: globalOptions(),
		})
		await flushPromises()

		expect(wrapper.get('.task').attributes('data-is-overdue')).toBe('true')
		expect(wrapper.find('.dueDate .overdue-indicator').exists(), 'overdue icon').toBe(true)
		const due = wrapper.get('.dueDate time').text()
		expect(due).toBe('task.detail.due')
		expect(due).not.toMatch(/^[–-]/)

		const repeatIcon = wrapper.findAll('.project-task-icon').find(span => span.html().includes('history'))
		expect(repeatIcon, 'repeat icon').toBeDefined()
		expect((repeatIcon!.element as HTMLElement).dataset.tooltip).toBe('task.repeat.describe.weeklyOn|{"n":1,"days":"Friday"}|1')
	})
})

// Undo after checking off a recurring task sends the server's own completion record back in one
// write (PR #4362 snapshot/callback approach, upstream author credited there; its restore write is
// the completion_restore directive). The client never rebuilds the rule, so a lowered COUNT, a
// read-only rule or an ended series cannot be lost between two writes.
describe('undo after completing a repeating task', () => {
	const DUE = '2026-01-01T12:00:00Z'
	const NEXT_DAY = '2026-01-02T12:00:00Z'
	const ZERO = '0001-01-01T00:00:00Z'

	function undoRecord(taskId = 7, restoredCount = 2) {
		const state = {done: false, due_date: DUE, start_date: ZERO, end_date: ZERO, description: '', reminders: [], repeats_from_current_date: false}
		return {
			task_id: taskId,
			expected: {...state, project_id: 1, done_at: ZERO, due_date: NEXT_DAY, repeats_rrule: `FREQ=DAILY;COUNT=${restoredCount - 1}`},
			restore: {...state, done_at: ZERO, repeats_rrule: `FREQ=DAILY;COUNT=${restoredCount}`},
		}
	}

	function patchBody(call: unknown[]) {
		return (call[0] as {body: {op: string, path: string, value: unknown}[]}).body
	}

	async function check(row: ITask, completed: ITask) {
		const {success} = await import('@/message')
		vi.mocked(success).mockClear()
		sdk.patchTasksRead.mockResolvedValueOnce({data: completed})
		const wrapper = mountRow(row)
		wrapper.getComponent({name: 'FancyCheckbox'}).vm.$emit('update:modelValue', true)
		await flushPromises()
		await vi.advanceTimersByTimeAsync(300)
		await flushPromises()
		const actions = vi.mocked(success).mock.calls.at(-1)?.[1] as {callback: () => void}[] | undefined
		expect(actions?.[0], 'undo action').toBeDefined()
		return {wrapper, undo: actions![0].callback}
	}

	async function undoOnce(undo: () => void) {
		undo()
		await flushPromises()
		await vi.advanceTimersByTimeAsync(0)
		await flushPromises()
	}

	beforeEach(() => {
		setActivePinia(createPinia())
		auth.settings = {timezone: 'UTC', week_start: 1, frontend_settings: {}}
		sdk.patchTasksRead.mockReset()
		vi.useFakeTimers({shouldAdvanceTime: true})
	})

	afterEach(() => {
		vi.useRealTimers()
	})

	// Risk: Undo that clears the rule first loses the series if interrupted, and rebuilds COUNT from a client snapshot.
	it('restores a lowered COUNT with one write that carries the server record unchanged', async () => {
		const repeat = {freq: 'daily', interval: 1, count: 2} as TaskRepeat
		const row = {...theTask, done: false, due_date: DUE, repeat} as ITask
		const record = undoRecord()
		const completed = {...theTask, done: false, due_date: NEXT_DAY, repeat: {...repeat, count: 1}, completion_undo: record} as ITask
		const {undo} = await check(row, completed)
		sdk.patchTasksRead.mockResolvedValueOnce({data: {...row}})
		await undoOnce(undo)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(2)
		expect(patchBody(sdk.patchTasksRead.mock.calls[1])).toEqual([{op: 'add', path: '/completion_restore', value: record}])
	})

	// Risk: a successful Undo that can be repeated consumes data (a second restore on a changed task).
	it('a successful Undo cannot be used again', async () => {
		const row = {...theTask, done: false, due_date: DUE, repeat: {freq: 'daily', interval: 1, count: 2}} as ITask
		const completed = {...row, due_date: NEXT_DAY, completion_undo: undoRecord()} as ITask
		const {undo} = await check(row, completed)
		sdk.patchTasksRead.mockResolvedValue({data: {...row}})
		await undoOnce(undo)
		await undoOnce(undo)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(2)
	})

	// Risk: a double click while the restore is in flight sends two writes.
	it('sends nothing while an Undo is still in flight', async () => {
		const row = {...theTask, done: false, due_date: DUE, repeat: {freq: 'daily', interval: 1, count: 2}} as ITask
		const {undo} = await check(row, {...row, due_date: NEXT_DAY, completion_undo: undoRecord()} as ITask)
		const restore = deferred()
		sdk.patchTasksRead.mockReturnValueOnce(restore.promise)
		await undoOnce(undo)
		await undoOnce(undo)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(2)
		restore.resolve({data: {...row}})
		await flushPromises()
	})

	// Risk: a refused restore (task changed after completion) is retried through a rule-clearing fallback.
	it('shows the error and makes no further write when the server refuses the restore', async () => {
		const {error} = await import('@/message')
		vi.mocked(error).mockClear()
		const row = {...theTask, done: false, due_date: DUE, repeat: {freq: 'daily', interval: 1, count: 2}} as ITask
		const {undo} = await check(row, {...row, due_date: NEXT_DAY, completion_undo: undoRecord()} as ITask)
		sdk.patchTasksRead.mockRejectedValueOnce(new Error('conflict'))
		await undoOnce(undo)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(2)
		expect(vi.mocked(error)).toHaveBeenCalled()
		expect(patchBody(sdk.patchTasksRead.mock.calls[1]).map(op => op.path)).toEqual(['/completion_restore'])
	})

	// Risk: undoing an earlier check restores a later check's state.
	it('undoing an earlier check sends that check\'s record, not a later one', async () => {
		const {success} = await import('@/message')
		vi.mocked(success).mockClear()
		const repeat = {freq: 'daily', interval: 1, count: 3} as TaskRepeat
		const first = {...theTask, done: false, due_date: DUE, repeat} as ITask
		const secondRecord = undoRecord(7, 3)
		const second = {...first, due_date: NEXT_DAY, completion_undo: secondRecord} as ITask
		const third = {...first, due_date: '2026-01-03T12:00:00Z', completion_undo: undoRecord(7, 2)} as ITask
		sdk.patchTasksRead.mockResolvedValueOnce({data: second})
		sdk.patchTasksRead.mockResolvedValueOnce({data: third})
		sdk.patchTasksRead.mockResolvedValue({data: {...first}})
		const wrapper = mountRow(first)
		const checkbox = () => wrapper.getComponent({name: 'FancyCheckbox'}).vm
		checkbox().$emit('update:modelValue', true)
		await flushPromises()
		await vi.advanceTimersByTimeAsync(300)
		await flushPromises()
		const firstUndo = (vi.mocked(success).mock.calls.at(-1)?.[1] as {callback: () => void}[])[0]
		await wrapper.setProps({theTask: second})
		checkbox().$emit('update:modelValue', true)
		await flushPromises()
		await vi.advanceTimersByTimeAsync(300)
		await flushPromises()

		await undoOnce(firstUndo.callback)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(3)
		expect(patchBody(sdk.patchTasksRead.mock.calls[2])).toEqual([{op: 'add', path: '/completion_restore', value: secondRecord}])
	})

	// Risk: a read-only rule (parts the structured repeat cannot carry) is rewritten from a lossy client snapshot.
	it('never writes a repeat for a read-only rule: the record alone restores it', async () => {
		const repeat = {freq: 'yearly', interval: 1, count: 3, read_only: true} as TaskRepeat
		const row = {...theTask, done: false, due_date: DUE, repeat} as ITask
		const record = undoRecord(7, 3)
		const {undo} = await check(row, {...row, due_date: NEXT_DAY, repeat: {...repeat, count: 2}, completion_undo: record} as ITask)
		sdk.patchTasksRead.mockResolvedValueOnce({data: {...row}})
		await undoOnce(undo)

		expect(patchBody(sdk.patchTasksRead.mock.calls[1])).toEqual([{op: 'add', path: '/completion_restore', value: record}])
	})

	// Control: a completion with no server record (non-repeating) still reopens with one ordinary save.
	it('reopens a non-repeating task with one save, as before', async () => {
		const row = {...theTask, done: false, due_date: DUE} as ITask
		const {undo} = await check(row, {...row, done: true} as ITask)
		sdk.patchTasksRead.mockResolvedValueOnce({data: {...row}})
		await undoOnce(undo)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(2)
		const body = patchBody(sdk.patchTasksRead.mock.calls[1])
		expect(body.find(op => op.path === '/done')?.value).toBe(false)
		expect(body.find(op => op.path === '/repeat')).toBeUndefined()
	})
})
