import type {RelationKind} from '@/helpers/relationChoices'

// Compatibility names for untouched consumers, checked against the generated union.
export const RELATION_KIND = {
	SUBTASK: 'subtask',
	PARENTTASK: 'parenttask',
	RELATED: 'related',
	DUPLICATES: 'duplicates',
	BLOCKING: 'blocking',
	BLOCKED: 'blocked',
	PROCEDES: 'precedes',
	FOLLOWS: 'follows',
	COPIEDFROM: 'copiedfrom',
	COPIEDTO: 'copiedto',
} as const satisfies Record<string, RelationKind>

export type IRelationKind = RelationKind

export const RELATION_KINDS = [...Object.values(RELATION_KIND)] as const
