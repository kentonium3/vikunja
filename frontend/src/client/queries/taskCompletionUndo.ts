import {patchTasksRead, type Task, type TaskCompletionRecord} from '@/client/generated'
import {contextMutationOptions} from './contextMutation'
import {invalidateTaskMembership, replaceTaskEverywhere} from './taskCache'
import {normalizeTask} from './tasks'
import {reconcileDoneBuckets, splitWriteOutcome} from './taskMutations'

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
