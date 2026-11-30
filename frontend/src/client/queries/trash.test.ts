import {beforeEach, describe, it, expect, vi} from 'vitest'
import {QueryClient, QueryObserver} from '@tanstack/vue-query'
import {
	deleteProjectMutationOptions,
	deleteTaskPermanentlyMutationOptions,
	emptyTaskTrashMutationOptions,
	projectInTrashFromError,
	restoreProjectMutationOptions,
	restoreTaskMutationOptions,
	taskInTrashFromError,
	trashDaysLeft,
	trashedProjectsQuery,
	trashedTasksQuery,
	trashKeys,
} from './trash'
import {timeEntryKeys} from './timeEntries'
import {kanbanKeys, normalizeBucket, type BoardData} from './kanban'
import {taskQuery, taskKeys} from './tasks'
import {
	normalizeProject,
	projectKeys,
	type ProjectListResult,
} from './projects'
import {ApiError} from '@/client/problem'
import {error} from '@/message'

const sdk = vi.hoisted(() => ({
	tasksTrashList: vi.fn(),
	tasksRestore: vi.fn(),
	tasksRead: vi.fn(),
	tasksDeletePermanently: vi.fn(),
	tasksTrashEmpty: vi.fn(),
	projectsDelete: vi.fn(),
	projectsRestore: vi.fn(),
	projectsTrashList: vi.fn(),
}))
vi.mock('@/client/generated', () => sdk)
vi.mock('@/message', () => ({
	success: vi.fn(),
	error: vi.fn(),
}))

function seedTrash(client: QueryClient) {
	client.setQueryData(trashKeys.taskList(1), {
		items: [
			{
				id: 1,
				title: 'keep',
			},
			{
				id: 2,
				title: 'restore',
			},
		],
		page: 1,
		per_page: 2,
		total: 3,
		total_pages: 2,
	})
	client.setQueryData(timeEntryKeys.list('', 'UTC', 1), {
		items: [],
		page: 1,
		per_page: 50,
		total: 0,
		total_pages: 0,
	})
}

it('normalizes the trashed tasks of a page', async () => {
	const client = new QueryClient()
	sdk.tasksTrashList.mockResolvedValue({
		data: {
			items: [
				{id: 3},
				{
					id: 4,
					can_delete_permanently: true,
				},
			],
			page: 2,
			per_page: 50,
			total: 51,
			total_pages: 2,
		},
	})

	const page = await client.fetchQuery(trashedTasksQuery(2))

	expect(sdk.tasksTrashList).toHaveBeenCalledWith(expect.objectContaining({query: {page: 2}}))
	expect(page.total).toBe(51)
	expect(page.items[0]).toMatchObject({
		id: 3,
		title: '',
		labels: [],
		can_delete_permanently: false,
	})
	expect(page.items[1]).toMatchObject({
		id: 4,
		can_delete_permanently: true,
	})
})

it('drops a restored task from the trash and marks time entries stale', async () => {
	const client = new QueryClient()
	seedTrash(client)
	sdk.tasksRestore.mockResolvedValue({
		data: {
			id: 2,
			title: 'restore',
		},
	})
	sdk.tasksRead.mockResolvedValue({
		data: {
			relations: {hierarchy: [], dependency: [], association: [], duplication: [], lineage: []},
			id: 2,
			title: 'restore',
		},
	})

	await client.getMutationCache().build(client, restoreTaskMutationOptions()).execute(2)

	expect(sdk.tasksRestore).toHaveBeenCalledWith({path: {task: 2}})
	expect(client.getQueryData(trashKeys.taskList(1))).toMatchObject({
		items: [{id: 1}],
		total: 2,
		total_pages: 1,
	})
	expect(client.getQueryState(timeEntryKeys.list('', 'UTC', 1))?.isInvalidated).toBe(true)
})

it('patches the restored card into scrolled boards and refetches only filter boards', async () => {
	const client = new QueryClient()
	seedTrash(client)
	client.setQueryData(projectKeys.detail(5), {
		id: 5,
		views: [
			{
				id: 6,
				bucket_configuration_mode: 'manual',
				default_bucket_id: 3,
			},
			{
				id: 9,
				bucket_configuration_mode: 'filter',
			},
		],
	})
	const readBoard = vi.fn().mockResolvedValue({
		buckets: [normalizeBucket({
			id: 3,
			count: 30,
			tasks: [{id: 1}],
		})],
		pages: {3: 1},
	})
	const readFilterBoard = vi.fn().mockResolvedValue({
		buckets: [],
		pages: {},
	})
	const readOtherBoard = vi.fn().mockResolvedValue({
		buckets: [],
		pages: {},
	})
	const observers = [
		new QueryObserver(client, {
			queryKey: kanbanKeys.board(5, 6),
			queryFn: readBoard,
		}),
		new QueryObserver(client, {
			queryKey: kanbanKeys.board(5, 9),
			queryFn: readFilterBoard,
		}),
		new QueryObserver(client, {
			queryKey: kanbanKeys.board(7, 8),
			queryFn: readOtherBoard,
		}),
	].map(observer => observer.subscribe(() => {}))
	await vi.waitFor(() => {
		expect(readBoard).toHaveBeenCalledTimes(1)
		expect(readFilterBoard).toHaveBeenCalledTimes(1)
		expect(readOtherBoard).toHaveBeenCalledTimes(1)
		expect(client.getQueryData(kanbanKeys.board(5, 6))).toBeDefined()
	})
	client.setQueryData<BoardData>(kanbanKeys.board(5, 6), current => current && {
		...current,
		pages: {3: 2},
	})
	sdk.tasksRestore.mockResolvedValue({
		data: {
			id: 2,
			title: 'restore',
			project_id: 5,
		},
	})
	sdk.tasksRead.mockResolvedValue({
		data: {
			relations: {hierarchy: [], dependency: [], association: [], duplication: [], lineage: []},
			id: 2,
			title: 'restore',
			project_id: 5,
		},
	})

	await client.getMutationCache().build(client, restoreTaskMutationOptions()).execute(2)
	observers.forEach(stop => stop())

	const board = client.getQueryData<BoardData>(kanbanKeys.board(5, 6))!
	expect(board.buckets[0].tasks.map(task => task.id)).toEqual([
		2,
		1,
	])
	expect(board.buckets[0].count).toBe(31)
	expect(board.pages).toEqual({3: 2})
	expect(readBoard).toHaveBeenCalledTimes(1)
	expect(readFilterBoard).toHaveBeenCalledTimes(2)
	expect(readOtherBoard).toHaveBeenCalledTimes(1)
})

it('patches the restored card with the full task detail', async () => {
	const client = new QueryClient()
	client.setQueryData(projectKeys.detail(5), {
		id: 5,
		views: [{
			id: 6,
			bucket_configuration_mode: 'manual',
			default_bucket_id: 3,
		}],
	})
	client.setQueryData(kanbanKeys.board(5, 6), {
		buckets: [normalizeBucket({
			id: 3,
			count: 1,
			tasks: [{
				id: 1,
				position: 400,
			}],
		})],
		pages: {3: 1},
	})
	sdk.tasksRestore.mockResolvedValue({
		data: {
			id: 2,
			project_id: 5,
		},
	})
	sdk.tasksRead.mockResolvedValue({
		data: {
			relations: {hierarchy: [], dependency: [], association: [], duplication: [], lineage: []},
			id: 2,
			project_id: 5,
			identifier: 'P-2',
			labels: [{
				id: 7,
				title: 'urgent',
			}],
		},
	})

	await client.getMutationCache().build(client, restoreTaskMutationOptions()).execute(2)

	expect(sdk.tasksRead).toHaveBeenCalledWith(expect.objectContaining({path: {task: 2}}))
	expect(client.getQueryData<BoardData>(kanbanKeys.board(5, 6))?.buckets[0].tasks[0]).toMatchObject({
		id: 2,
		identifier: 'P-2',
		labels: [{id: 7}],
		position: 200,
	})
})

it('keeps the fallback restored card but surfaces incomplete discovery', async () => {
	const {success} = await import('@/message')
	vi.mocked(success).mockClear()
	vi.mocked(error).mockClear()
	const client = new QueryClient()
	seedTrash(client)
	client.setQueryData(projectKeys.detail(1), {id: 1, views: [{id: 2, bucket_configuration_mode: 'manual', default_bucket_id: 3}]})
	const board = kanbanKeys.board(1, 2)
	client.setQueryData(board, {buckets: [normalizeBucket({id: 3, tasks: []})], pages: {3: 2}})
	sdk.tasksRestore.mockResolvedValue({
		data: {
			id: 2,
			project_id: 1,
			title: 'restore',
		},
	})
	const cause = new Error('network')
	sdk.tasksRead.mockRejectedValue(cause)

	// Preserve fallback/error behavior without reporting discovery complete.
	await expect(client.getMutationCache().build(client, restoreTaskMutationOptions()).execute(2)).rejects.toBe(cause)
	expect(client.getQueryData<BoardData>(board)?.buckets[0].tasks[0]).toMatchObject({id: 2, title: 'restore', labels: []})
	expect(error).toHaveBeenCalledWith(cause)
	expect(client.getQueryData(trashKeys.taskList(1))).toMatchObject({items: [{id: 1}]})
	expect(success).not.toHaveBeenCalled()
})

it('drops a permanently deleted task from the trash', async () => {
	const client = new QueryClient()
	seedTrash(client)
	sdk.tasksDeletePermanently.mockResolvedValue({})

	await client.getMutationCache().build(client, deleteTaskPermanentlyMutationOptions()).execute(1)

	expect(sdk.tasksDeletePermanently).toHaveBeenCalledWith({path: {task: 1}})
	expect(client.getQueryData(trashKeys.taskList(1))).toMatchObject({
		items: [{id: 2}],
		total: 2,
		total_pages: 1,
	})
})

it('marks the trash and time entries stale after emptying the trash', async () => {
	const client = new QueryClient()
	seedTrash(client)
	sdk.tasksTrashEmpty.mockResolvedValue({})

	client.setQueryData(trashKeys.taskCount, {total: 2, by_others: 1})

	await client.getMutationCache().build(client, emptyTaskTrashMutationOptions()).execute({includeOthers: false})

	expect(sdk.tasksTrashEmpty).toHaveBeenCalledWith({query: {include_others: false}})
	expect(client.getQueryState(trashKeys.taskList(1))?.isInvalidated).toBe(true)
	expect(client.getQueryState(trashKeys.taskCount)?.isInvalidated).toBe(true)
	expect(client.getQueryState(timeEntryKeys.list('', 'UTC', 1))?.isInvalidated).toBe(true)
})

it('drops a restored project from the trash and marks time entries stale', async () => {
	const client = new QueryClient()
	seedTrash(client)
	client.setQueryData(trashKeys.projectList(1), {
		items: [{id: 1, title: 'keep'}, {id: 2, title: 'restore'}],
		page: 1,
		per_page: 2,
		total: 3,
		total_pages: 2,
	})
	client.setQueryData(taskKeys.detail(5), {id: 5})
	sdk.projectsRestore.mockResolvedValue({data: {id: 2, title: 'restore'}})

	await client.getMutationCache().build(client, restoreProjectMutationOptions()).execute(2)

	expect(sdk.projectsRestore).toHaveBeenCalledWith({path: {id: 2}})
	expect(client.getQueryData(trashKeys.projectList(1))).toMatchObject({items: [{id: 1}], total: 2})
	expect(client.getQueryState(timeEntryKeys.list('', 'UTC', 1))?.isInvalidated).toBe(true)
	expect(client.getQueryState(taskKeys.detail(5))?.isInvalidated).toBe(true)
})

describe('deleteProjectMutationOptions', () => {
	const project = (id: number, parent_project_id = 0) => normalizeProject({id, title: 'Project', parent_project_id})

	it('removes a deleted project, all descendants, and their detail entries', async () => {
		const client = new QueryClient()
		client.setQueryData<ProjectListResult>(projectKeys.list(), {
			projects: [
				project(1),
				project(2, 1),
				project(3, 2),
				project(4),
			],
			favoriteProject: null,
			savedFilterProjects: [project(-2)],
		})
		for (const id of [1, 2, 3, 4]) {
			client.setQueryData(projectKeys.detail(id), project(id))
		}
		sdk.projectsDelete.mockResolvedValue({data: undefined})

		await client.getMutationCache().build(client, deleteProjectMutationOptions()).execute(1)

		expect(sdk.projectsDelete).toHaveBeenCalledWith({path: {id: 1}})
		expect(client.getQueryData<ProjectListResult>(projectKeys.list())?.projects.map(p => p.id)).toEqual([4])
		expect(client.getQueryData(projectKeys.detail(1))).toBeUndefined()
		expect(client.getQueryData(projectKeys.detail(2))).toBeUndefined()
		expect(client.getQueryData(projectKeys.detail(3))).toBeUndefined()
		expect(client.getQueryData(projectKeys.detail(4))).toBeDefined()
	})

	it('marks time entries, task lists and task details stale', async () => {
		const client = new QueryClient()
		seedTrash(client)
		client.setQueryData(taskKeys.list({}), [])
		client.setQueryData(taskKeys.detail(5), {id: 5})
		sdk.projectsDelete.mockResolvedValue({data: undefined})

		await client.getMutationCache().build(client, deleteProjectMutationOptions()).execute(1)

		expect(client.getQueryState(timeEntryKeys.list('', 'UTC', 1))?.isInvalidated).toBe(true)
		expect(client.getQueryState(taskKeys.list({}))?.isInvalidated).toBe(true)
		expect(client.getQueryState(taskKeys.detail(5))?.isInvalidated).toBe(true)
	})
})

describe('taskInTrashFromError', () => {
	it('reads the details of a trashed task', () => {
		const details = {
			id: 1,
			project_id: 1,
			deleted_at: '2026-01-01T00:00:00Z',
			can_restore: true,
		}
		expect(taskInTrashFromError(new ApiError({
			status: 404,
			code: 4040,
			detail: 'in trash',
			details,
		}))).toEqual(details)
	})
	it('ignores a plain not found', () => {
		expect(taskInTrashFromError(new ApiError({
			status: 404,
			code: 4002,
			detail: 'not found',
		}))).toBeNull()
	})
})

describe('projectInTrashFromError', () => {
	it('reads the details of a trashed project', () => {
		const details = {
			id: 1,
			deleted_at: '2026-01-01T00:00:00Z',
			can_restore: true,
		}
		expect(projectInTrashFromError(new ApiError({
			status: 404,
			code: 3018,
			detail: 'in trash',
			details,
		}))).toEqual(details)
	})
	it('ignores a plain not found', () => {
		expect(projectInTrashFromError(new ApiError({
			status: 404,
			code: 3001,
			detail: 'not found',
		}))).toBeNull()
	})
	it('ignores a trashed task', () => {
		expect(projectInTrashFromError(new ApiError({
			status: 404,
			code: 4040,
			detail: 'in trash',
			details: {project_id: 1},
		}))).toBeNull()
	})
})

it('normalizes trashed projects and orders sub-projects below their parents', async () => {
	const client = new QueryClient()
	sdk.projectsTrashList.mockResolvedValue({
		data: {
			items: [
				{
					id: 1,
					hex_color: 'ff0000',
					trashed_sub_projects: [
						{
							id: 2,
							parent_project_id: 1,
							depth: 1,
						},
						{
							id: 3,
							parent_project_id: 1,
							depth: 1,
						},
						{
							id: 4,
							parent_project_id: 3,
							depth: 2,
						},
						{
							id: 5,
							parent_project_id: 2,
							depth: 2,
						},
					],
				},
			],
			page: 1,
			per_page: 50,
			total: 1,
			total_pages: 1,
		},
	})

	const page = await client.fetchQuery(trashedProjectsQuery(1))

	expect(sdk.projectsTrashList).toHaveBeenCalledWith(expect.objectContaining({query: {page: 1}}))
	expect(page.items[0]?.hex_color).toBe('#ff0000')
	expect(page.items[0]?.trashed_sub_projects?.map(({id, depth}) => ({
		id,
		depth,
	}))).toEqual([
		{
			id: 2,
			depth: 1,
		},
		{
			id: 5,
			depth: 2,
		},
		{
			id: 3,
			depth: 1,
		},
		{
			id: 4,
			depth: 2,
		},
	])
})

describe('trashDaysLeft', () => {
	const now = new Date('2026-01-11T12:00:00Z')
	it('counts down from 30 days', () => {
		expect(trashDaysLeft('2026-01-11T12:00:00Z', now)).toBe(30)
		expect(trashDaysLeft('2026-01-01T12:00:00Z', now)).toBe(20)
	})
	it('never goes below zero', () => {
		expect(trashDaysLeft('2025-01-01T00:00:00Z', now)).toBe(0)
	})
})

describe('restored blocker discovery', () => {
	beforeEach(() => vi.resetAllMocks())
	it('discovers from the restored blocker after a dependant was fetched during trash and awaits its server state', async () => {
		const client = new QueryClient({defaultOptions: {queries: {retry: false}}})
		const query = taskQuery(2, ['relation_state'] as never)
		// While blocker 1 was trashed, the server omitted that link from task 2.
		sdk.tasksRead.mockResolvedValueOnce({data: {id: 2, relations: {dependency: []}, blocking_count: 0, is_blocked: false}})
		await client.fetchQuery(query)
		const observer = new QueryObserver(client, {queryKey: query.queryKey, queryFn: query.queryFn, staleTime: Infinity})
		const stop = observer.subscribe(() => {})
		let release!: (value: {data: object}) => void
		const refresh = new Promise<{data: object}>(resolve => { release = resolve })
		sdk.tasksRestore.mockResolvedValue({data: {id: 1}})
		sdk.tasksRead.mockImplementation(({path}) => path.task === 1
			? Promise.resolve({data: {id: 1, relations: {dependency: [{other_task_id: 2, role: 'dependant', strength: 'hard', relation_kind: 'blocking'}]}}})
			: refresh)
		let settled = false
		const pending = client.getMutationCache().build(client, restoreTaskMutationOptions()).execute(1).finally(() => { settled = true })
		try {
			await vi.waitFor(() => expect(sdk.tasksRead).toHaveBeenCalledWith(expect.objectContaining({path: {task: 1}})))
			expect(sdk.tasksRestore.mock.invocationCallOrder[0]).toBeLessThan(sdk.tasksRead.mock.invocationCallOrder[1])
			await vi.waitFor(() => expect(sdk.tasksRead).toHaveBeenCalledWith(expect.objectContaining({path: {task: 2}, query: {expand: ['relation_state']}})))
			// The initial fetch is also task 2: use total calls to prove the post-restore refetch.
			await vi.waitFor(() => expect(sdk.tasksRead.mock.calls.filter(([arg]) => arg.path.task === 2)).toHaveLength(2))
			expect(settled).toBe(false)
			expect(client.getQueryData(query.queryKey)).toMatchObject({blocking_count: 0, is_blocked: false})
			release({data: {id: 2, blocking_count: 5, is_blocked: true}})
			await pending
			expect(client.getQueryData(query.queryKey)).toMatchObject({blocking_count: 5, is_blocked: true})
		} finally { release({data: {id: 2}}); await pending.catch(() => {}); stop(); client.clear() }
	})
})
