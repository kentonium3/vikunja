import {beforeEach, describe, expect, it, vi} from 'vitest'
import {QueryClient} from '@tanstack/vue-query'
import {taskKeys} from './tasks'
import {kanbanKeys, type BoardData} from './kanban'
import {projectKeys} from './projects'
import {splitWriteOutcome, updateTaskMutationOptions, writeOutcomeOf} from './taskMutations'
import {mount, flushPromises} from '@vue/test-utils'
import {defineComponent} from 'vue'
import {VueQueryPlugin} from '@tanstack/vue-query'
import {restoreCompletionMutationOptions} from './taskCompletionUndo'
import {useTaskCompletion} from '@/composables/useTaskCompletion'
import type {Task, TaskCompletionRecord} from '@/client/generated'

const sdk = vi.hoisted(() => ({patchTasksRead: vi.fn()}))
vi.mock('@/client/generated', () => sdk)
vi.mock('@/message', () => ({
	error: vi.fn(),
	success: vi.fn(),
	translatedError: (message: string) => new Error(message),
}))
vi.mock('@/client/requestContext', () => ({
	captureClientRequestContext: () => 1,
	assertClientRequestContext: vi.fn(),
	isClientRequestContextCurrent: vi.fn(() => true),
	isRequestContextAbort: () => false,
}))

const ZERO = '0001-01-01T00:00:00Z'
const state = {done: false, start_date: ZERO, end_date: ZERO, description: '', reminders: [], repeats_from_current_date: false}
// Raw-only values (nonzero done_at, DTSTART in the rule) must travel untouched.
const record: TaskCompletionRecord = {
	task_id: 5,
	expected: {...state, project_id: 1, done_at: '2026-01-01T12:00:00Z', due_date: '2026-01-02T12:00:00Z', repeats_rrule: 'DTSTART:20260101T120000Z\nRRULE:FREQ=DAILY;COUNT=1'},
	restore: {...state, done_at: ZERO, due_date: '2026-01-01T12:00:00Z', repeats_rrule: 'DTSTART:20260101T120000Z\nRRULE:FREQ=DAILY;COUNT=2'},
}

describe('completion undo', () => {
	beforeEach(() => { sdk.patchTasksRead.mockReset() })

	// Risk: the record is dropped or taken from the cache, so Undo restores a client guess.
	it('keeps the server record beside the task and out of the cache', () => {
		const {task, outcome} = splitWriteOutcome({id: 5, completion_undo: record})
		expect(task).not.toHaveProperty('completion_undo')
		expect(outcome.completionUndo).toBe(record)
		expect(writeOutcomeOf({id: 5})).toEqual({})
	})

	// Risk: Undo sends more than one write, or alters the record (COUNT, DTSTART, done_at).
	it('restores with exactly one patch add of the record, unchanged, and updates the cache', async () => {
		const client = new QueryClient()
		client.setQueryData(taskKeys.detail(5), {id: 5, title: 'water', due_date: '2026-01-02T12:00:00Z'})
		sdk.patchTasksRead.mockResolvedValue({data: {id: 5, due_date: '2026-01-01T12:00:00Z'}})
		const restored = await client.getMutationCache()
			.build(client, restoreCompletionMutationOptions())
			.execute(record)

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(1)
		expect(sdk.patchTasksRead.mock.calls[0][0]).toMatchObject({
			path: {task: 5},
			body: [{op: 'add', path: '/completion_restore', value: record}],
		})
		expect(sdk.patchTasksRead.mock.calls[0][0].body[0].value).toBe(record)
		expect(restored.due_date).toBe('2026-01-01T12:00:00Z')
		expect(client.getQueryData<Task>(taskKeys.detail(5))).toMatchObject({title: 'water', due_date: '2026-01-01T12:00:00Z'})
	})

	// Risk: a refused restore (409) falls back to clearing or retrying with other writes.
	it('rethrows a refusal after the single write and reports it', async () => {
		const {error} = await import('@/message')
		const client = new QueryClient()
		sdk.patchTasksRead.mockRejectedValue(new Error('conflict'))
		await expect(client.getMutationCache()
			.build(client, restoreCompletionMutationOptions())
			.execute(record)).rejects.toThrow('conflict')

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(1)
		expect(error).toHaveBeenCalled()
	})

	// Risk: Undo reopens a card the completion moved to Done, and the board keeps it there.
	it('moves the reopened card out of the Done bucket', async () => {
		const client = new QueryClient()
		client.setQueryData(projectKeys.detail(1), {id: 1, views: [{id: 2, done_bucket_id: 4, default_bucket_id: 3}]})
		client.setQueryData(kanbanKeys.board(1, 2), {
			buckets: [
				{id: 3, project_view_id: 2, title: 'To-Do', count: 0, tasks: []},
				{id: 4, project_view_id: 2, title: 'Done', count: 1, tasks: [{id: 5, project_id: 1, done: true}]},
			],
		})
		sdk.patchTasksRead.mockResolvedValue({data: {id: 5, project_id: 1, done: false}})
		await client.getMutationCache().build(client, restoreCompletionMutationOptions()).execute(record)

		const board = client.getQueryData<BoardData>(kanbanKeys.board(1, 2))
		expect(board?.buckets.find(bucket => bucket.id === 4)?.tasks).toEqual([])
		expect(board?.buckets.find(bucket => bucket.id === 3)?.tasks.map(task => task.id)).toEqual([5])
	})

	// Risk: upstream's shared completion (lists, Kanban, relations, detail) undoes a recurring task from a
	// client snapshot, which restores the dates but not the RRULE COUNT. It must send the server's record once.
	it('undoes a recurring completion from any entry point with the server record in one write', async () => {
		const client = new QueryClient()
		sdk.patchTasksRead.mockResolvedValueOnce({data: {id: 5, done: false, completion_undo: record}})
		let completion: ReturnType<typeof useTaskCompletion> | undefined
		mount(defineComponent({setup() {
			completion = useTaskCompletion()
			return () => null
		}}), {global: {plugins: [[VueQueryPlugin, {queryClient: client}]]}})
		const result = await completion!.setDone({id: 5, done: false}, true)
		sdk.patchTasksRead.mockResolvedValueOnce({data: {id: 5, done: false}})
		await result!.undo()
		await flushPromises()

		expect(sdk.patchTasksRead).toHaveBeenCalledTimes(2)
		expect(sdk.patchTasksRead.mock.calls[1]![0].body).toEqual([{op: 'add', path: '/completion_restore', value: record}])
	})

	// Risk (Codex review of the sync): a detail-view save while the restore is in flight writes the advanced
	// schedule back over the restored one. The restore must count as pending.
	it('reports pending while the restore of a recurring completion is in flight', async () => {
		const client = new QueryClient()
		sdk.patchTasksRead.mockResolvedValueOnce({data: {id: 5, done: false, completion_undo: record}})
		let completion: ReturnType<typeof useTaskCompletion> | undefined
		mount(defineComponent({setup() {
			completion = useTaskCompletion()
			return () => null
		}}), {global: {plugins: [[VueQueryPlugin, {queryClient: client}]]}})
		const result = await completion!.setDone({id: 5, done: false}, true)
		let respond: (value: unknown) => void = () => {}
		sdk.patchTasksRead.mockImplementationOnce(() => new Promise(resolve => { respond = resolve }))
		const undone = result!.undo()
		await flushPromises()
		expect(completion!.isPending.value).toBe(true)

		respond({data: {id: 5, done: false}})
		await undone
		await flushPromises()
		expect(completion!.isPending.value).toBe(false)
	})

	it('undoes a completion without a record by the opposite check', async () => {
		const client = new QueryClient()
		sdk.patchTasksRead.mockResolvedValueOnce({data: {id: 6, done: true}})
		let completion: ReturnType<typeof useTaskCompletion> | undefined
		mount(defineComponent({setup() {
			completion = useTaskCompletion()
			return () => null
		}}), {global: {plugins: [[VueQueryPlugin, {queryClient: client}]]}})
		const result = await completion!.setDone({id: 6, done: false}, true)
		sdk.patchTasksRead.mockResolvedValueOnce({data: {id: 6, done: false}})
		await result!.undo()
		await flushPromises()

		const body = sdk.patchTasksRead.mock.calls[1]![0].body as {path: string, value: unknown}[]
		expect(body.find(op => op.path === '/done')?.value).toBe(false)
		expect(body.some(op => op.path === '/completion_restore')).toBe(false)
	})
})
