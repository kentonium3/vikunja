import {describe, expect, it} from 'vitest'
import {relationChoices} from './relationChoices'
import {buildRelationArrows, type GanttBarPosition} from './ganttRelationArrows'
import type {Task as ITask} from '@/client/generated'
import {normalizeTask, type TaskResponse} from '@/client/queries/tasks'

function makeTask(id: number, overrides: Partial<ITask> = {}): TaskResponse {
	return normalizeTask({
		id,
		title: `Task ${id}`,
		related_tasks: {},
		...overrides,
	})
}

describe('buildRelationArrows', () => {
	it('returns empty array when no dependency relations exist', () => {
		const tasks = new Map<number, TaskResponse>([
			[1, makeTask(1)],
			[2, makeTask(2)],
		])
		const positions = new Map<number, GanttBarPosition>([
			[1, {x: 0, y: 20, width: 100, rowIndex: 0}],
			[2, {x: 50, y: 60, width: 100, rowIndex: 1}],
		])

		const result = buildRelationArrows(tasks, positions, new Map())
		expect(result).toHaveLength(0)
	})

	it('creates arrow for blocking relation', () => {
		const tasks = new Map<number, TaskResponse>([
			[1, makeTask(1, {related_tasks: {blocking: [makeTask(2)]}})],
			[2, makeTask(2, {related_tasks: {blocked: [makeTask(1)]}})],
		])
		const positions = new Map<number, GanttBarPosition>([
			[1, {x: 0, y: 20, width: 100, rowIndex: 0}],
			[2, {x: 150, y: 60, width: 100, rowIndex: 1}],
		])

		const result = buildRelationArrows(tasks, positions, new Map())

		expect(result).toHaveLength(1)
		expect(result[0].fromTaskId).toBe(1)
		expect(result[0].toTaskId).toBe(2)
		expect(result[0].startX).toBe(100) // x + width
		expect(result[0].endX).toBe(150)   // target x
		expect(result[0].color).toBe('var(--danger)')
		expect(result[0].relationKind).toBe('blocking')
	})

	it('creates arrow for precedes relation', () => {
		const tasks = new Map<number, TaskResponse>([
			[1, makeTask(1, {related_tasks: {precedes: [makeTask(2)]}})],
			[2, makeTask(2, {related_tasks: {follows: [makeTask(1)]}})],
		])
		const positions = new Map<number, GanttBarPosition>([
			[1, {x: 0, y: 20, width: 100, rowIndex: 0}],
			[2, {x: 150, y: 60, width: 100, rowIndex: 1}],
		])

		const result = buildRelationArrows(tasks, positions, new Map())

		expect(result).toHaveLength(1)
		expect(result[0].relationKind).toBe('precedes')
		expect(result[0].color).toBe('var(--grey-500)')
	})

	it('skips arrows when target task is not visible', () => {
		const tasks = new Map<number, TaskResponse>([
			[1, makeTask(1, {related_tasks: {blocking: [makeTask(99)]}})],
		])
		const positions = new Map<number, GanttBarPosition>([
			[1, {x: 0, y: 20, width: 100, rowIndex: 0}],
		])

		const result = buildRelationArrows(tasks, positions, new Map())
		expect(result).toHaveLength(0)
	})

	it('re-routes arrows to parent when child is collapsed', () => {
		const tasks = new Map<number, TaskResponse>([
			[1, makeTask(1, {related_tasks: {blocking: [makeTask(3)]}})],
			[2, makeTask(2)], // parent of task 3
			[3, makeTask(3, {related_tasks: {blocked: [makeTask(1)]}})],
		])
		const positions = new Map<number, GanttBarPosition>([
			[1, {x: 0, y: 20, width: 100, rowIndex: 0}],
			[2, {x: 50, y: 60, width: 200, rowIndex: 1}],
			// task 3 has no position (collapsed)
		])
		const hiddenToAncestor = new Map<number, number>([
			[3, 2],
		])

		const result = buildRelationArrows(tasks, positions, hiddenToAncestor)

		expect(result).toHaveLength(1)
		expect(result[0].toTaskId).toBe(2) // re-routed to parent
		expect(result[0].endX).toBe(50)    // parent's x
	})

	it('deduplicates bidirectional relations', () => {
		const tasks = new Map<number, TaskResponse>([
			[1, makeTask(1, {related_tasks: {blocking: [makeTask(2)]}})],
			[2, makeTask(2, {related_tasks: {blocked: [makeTask(1)]}})],
		])
		const positions = new Map<number, GanttBarPosition>([
			[1, {x: 0, y: 20, width: 100, rowIndex: 0}],
			[2, {x: 150, y: 60, width: 100, rowIndex: 1}],
		])

		const result = buildRelationArrows(tasks, positions, new Map())

		// Only one arrow, not two
		expect(result).toHaveLength(1)
	})
})


// Both stored kinds on the same pair must remain distinct.
describe('grouped dependency compatibility', () => {
	it('keeps hard/soft arrows distinct without changing dates, with typed choices as the positive control', () => {
		const target = makeTask(73)
		const source = makeTask(19, {
			start_date: '2026-03-01T00:00:00Z', end_date: '2026-03-07T00:00:00Z',
			related_tasks: {blocking: [target], precedes: [target]},
		})
		source.relations = {
			hierarchy: [], duplication: [], lineage: [], association: [],
			dependency: [
				{other_task_id: 73, relation_kind: 'blocking', role: 'dependant', strength: 'hard'},
				{other_task_id: 73, relation_kind: 'precedes', role: 'successor', strength: 'soft'},
			],
		}
		const tasks = new Map([[19, source], [73, target]])
		const dates = [...tasks.values()].map(t => [t.start_date, t.end_date, t.due_date, t.done])
		const positions = new Map([
			[19, {x: 10, y: 20, width: 90, rowIndex: 0}],
			[73, {x: 240, y: 70, width: 60, rowIndex: 1}],
		])
		expect(buildRelationArrows(tasks, positions, new Map()).map(a => [a.fromTaskId, a.toTaskId, a.relationKind, a.color]))
			.toEqual([[19, 73, 'blocking', 'var(--danger)'], [19, 73, 'precedes', 'var(--grey-500)']])
		expect([...tasks.values()].map(t => [t.start_date, t.end_date, t.due_date, t.done])).toEqual(dates)
		// Named positive control: the new typed vocabulary agrees on this same pair.
		for (const reference of source.relations.dependency) {
			expect(relationChoices[reference.relation_kind as 'blocking' | 'precedes']).toMatchObject({
				concern: 'dependency', role: reference.role, strength: reference.strength,
			})
		}
	})
})
