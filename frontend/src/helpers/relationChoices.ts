import type {TaskRelation, TaskRelationReference, TaskReadOneBody} from '@/client/generated'

export type RelationKind = NonNullable<TaskRelation['relation_kind']>
export type RelationConcern = keyof TaskReadOneBody['relations']
export interface RelationChoice {
	kind: RelationKind
	concern: RelationConcern
	role: TaskRelationReference['role']
	strength?: TaskRelationReference['strength']
	inverse: RelationKind
	offered_in_picker: boolean
}

// This is the authored UI vocabulary; the generated union and registry fixture check it.
export const relationChoices: Record<RelationKind, RelationChoice> = {
	parenttask: {kind: 'parenttask', concern: 'hierarchy', role: 'parent', inverse: 'subtask', offered_in_picker: true},
	subtask: {kind: 'subtask', concern: 'hierarchy', role: 'child', inverse: 'parenttask', offered_in_picker: true},
	blocked: {kind: 'blocked', concern: 'dependency', role: 'prerequisite', strength: 'hard', inverse: 'blocking', offered_in_picker: true},
	blocking: {kind: 'blocking', concern: 'dependency', role: 'dependant', strength: 'hard', inverse: 'blocked', offered_in_picker: true},
	follows: {kind: 'follows', concern: 'dependency', role: 'predecessor', strength: 'soft', inverse: 'precedes', offered_in_picker: true},
	precedes: {kind: 'precedes', concern: 'dependency', role: 'successor', strength: 'soft', inverse: 'follows', offered_in_picker: true},
	duplicateof: {kind: 'duplicateof', concern: 'duplication', role: 'canonical', inverse: 'duplicates', offered_in_picker: true},
	duplicates: {kind: 'duplicates', concern: 'duplication', role: 'duplicate', inverse: 'duplicateof', offered_in_picker: true},
	copiedfrom: {kind: 'copiedfrom', concern: 'lineage', role: 'source', inverse: 'copiedto', offered_in_picker: false},
	copiedto: {kind: 'copiedto', concern: 'lineage', role: 'copy', inverse: 'copiedfrom', offered_in_picker: false},
	related: {kind: 'related', concern: 'association', role: 'related', inverse: 'related', offered_in_picker: true},
}

export function isRelationKind(kind: string): kind is RelationKind {
	return Object.hasOwn(relationChoices, kind)
}

export function pickerChoiceForDefault(saved: string): RelationChoice {
	return isRelationKind(saved) && relationChoices[saved].offered_in_picker
		? relationChoices[saved]
		: relationChoices.related
}

export function relationDisplay(kind: string) {
	return isRelationKind(kind)
		? {...relationChoices[kind], writable: relationChoices[kind].offered_in_picker}
		: {kind, concern: 'association' as const, role: 'unclassified' as const, writable: false}
}
