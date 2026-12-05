import {useMutation} from '@tanstack/vue-query'
import {patchTasksRead, type Task, type TaskCompletionRecord} from '@/client/generated'
import {contextMutationOptions} from './contextMutation'
import {invalidateTaskMembership, replaceTaskEverywhere} from './taskCache'
import {normalizeTask} from './tasks'
import {reconcileDoneBuckets, splitWriteOutcome, writeOutcomeOf} from './taskMutations'

// Undo of one recurring completion. The snapshot/callback approach follows upstream
// go-vikunja/vikunja#4362 (credit to its author); its write is the server's completion_restore
// directive, so the client never rebuilds the COUNT, the rule or the dates from its cache.
// Risk guarded: a client snapshot restores the wrong COUNT, or a two-write Undo clears the rule first.
export function restoreCompletionMutationOptions() {
	return contextMutationOptions({
		mutationFn: async (record: TaskCompletionRecord): Promise<Task> => splitWriteOutcome((await patchTasksRead({
			path: {task: record.task_id},
			body: [{op: 'add', path: '/completion_restore', value: record}],
		})).data).task,
		// Risk: a card completed into the Done bucket stays there after Undo reopened it.
		onSuccess: (task, record, client) => {
			replaceTaskEverywhere(client, task)
			reconcileDoneBuckets(client, normalizeTask({...task, id: record.task_id}))
		},
		// A refusal refreshes the real state; the mutation reports the failure and nothing else is written.
		onSettled: ({task_id}, client) => invalidateTaskMembership(client, task_id, 'active'),
	})
}

export type CompletionUndoOptions = {
	// Extra guard, for example write permission or another save in flight.
	enabled?: () => boolean
	// Gets the restored task, or after a refusal the refetched current one, so a view can drop stale fields.
	onRestored?: (task: Task) => void
	// Refetches this task's own detail query after a refusal; never read from the cache.
	refetch?: () => Promise<Task | undefined>
}

// Shared by the detail view and the list: the toast callback for a completion response, or undefined
// when the response carries no record (an ordinary, non-recurring completion). It runs once per
// success and never while a restore is pending.
export function useCompletionUndo() {
	const restore = useMutation(restoreCompletionMutationOptions())

	function callbackFor(saved: Task, {enabled = () => true, onRestored, refetch}: CompletionUndoOptions = {}) {
		const record = writeOutcomeOf(saved).completionUndo
		if (!record) return undefined
		let used = false
		return async () => {
			if (used || restore.isPending.value || !enabled()) return
			used = true
			try {
				const restored = await restore.mutateAsync(record)
				onRestored?.(restored)
			} catch {
				// The mutation reports the failure and has refetched; the user may try the Undo again.
				used = false
				const current = await refetch?.()
				if (current) onRestored?.(current)
			}
		}
	}

	return {callbackFor, isPending: restore.isPending}
}
