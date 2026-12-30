import {computed} from 'vue'
import {useMutation} from '@tanstack/vue-query'
import type {Task} from '@/client/generated'
import {restoreCompletionMutationOptions} from '@/client/queries/taskCompletionUndo'
import {useUpdateTaskMutation, writeOutcomeOf} from '@/client/queries/taskMutations'
import {captureClientRequestContext, isClientRequestContextCurrent} from '@/client/requestContext'

export type TaskCompletion = {
	updated: Task
	done: boolean
	undo: () => Promise<Task | undefined>
}

// Upstream's shared completion and undo (go-vikunja/vikunja f7a41e5cb, 9b56f7c96, ec083eac0, 70589a4cb).
// Fork change: a recurring completion is undone with the server's completion record
// (completion_restore) in one write, not with a client snapshot of the dates. The record carries
// the dates, reminders, description and the exact RRULE with its COUNT, so the schedule comes back
// whole on every entry point, nested relations included.
// Risk guarded: a client snapshot restores the dates but not the COUNT, or a second write races the first.
export function useTaskCompletion(update = useUpdateTaskMutation()) {
	const restore = useMutation(restoreCompletionMutationOptions())
	const pending = new Set<number>()

	async function setDone(task: Task, done: boolean): Promise<TaskCompletion | undefined> {
		const {id} = task
		if (!id || pending.has(id)) return
		const context = captureClientRequestContext()
		pending.add(id)
		try {
			const updated = await update.mutateAsync({id, done})
			// Present only when this write completed a recurring task; any other change is undone by the opposite check.
			const record = writeOutcomeOf(updated).completionUndo

			// Fork: a successful Undo is spent (a second restore would be refused); a failed one may be retried.
			let used = false
			const undo = async () => {
				if (used || !isClientRequestContextCurrent(context) || pending.has(id)) return
				used = true
				pending.add(id)
				const write = record ? restore.mutateAsync(record) : update.mutateAsync({id, done: !done})
				return write
					.catch(() => {
						used = false
						return undefined
					})
					.finally(() => pending.delete(id))
			}
			return {updated, done, undo}
		} catch {
			// Queries and mutations report their own errors.
		} finally {
			pending.delete(id)
		}
	}

	// Fork: a restore in flight counts as pending, so no other save of the task can overwrite the restored schedule.
	const isPending = computed(() => update.isPending.value || restore.isPending.value)
	// Fork: only a completion or its Undo holds back a detail save; an ordinary save in flight does not.
	const isCompleting = (id: number) => pending.has(id)
	return {setDone, isPending, isCompleting}
}
