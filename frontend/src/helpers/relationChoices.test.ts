import {readFileSync} from 'node:fs'
import {resolve} from 'node:path'
import {describe, it, expect, vi} from 'vitest'
import {flushPromises, shallowMount} from '@vue/test-utils'
import {createI18n} from 'vue-i18n'
import {QueryClient, VueQueryPlugin} from '@tanstack/vue-query'
import {relationChoices, pickerChoiceForDefault, relationDisplay} from './relationChoices'
import type {RelationKind} from './relationChoices'
import en from '@/i18n/lang/en.json'

const descriptors = JSON.parse(readFileSync(resolve('../pkg/models/testdata/task_relation_descriptors.json'), 'utf8')) as {
	kind: RelationKind, concern: string, role: string, strength?: string, inverse: string, offered_in_picker: boolean
}[]

const {createRelation} = vi.hoisted(() => ({createRelation: vi.fn(async () => ({data: {}}))}))
vi.mock('@/client/generated', () => ({
	tasksRelationsCreate: createRelation,
	projectTasksList: vi.fn(async () => ({data: {items: [{id: 112, title: 'Suggestion 12', project_id: 1}]}})),
	tasksList: vi.fn(async () => ({data: {items: [{id: 112, title: 'Suggestion 12', project_id: 1}]}})),
}))
vi.mock('@/composables/useQuickAddTask', () => ({useQuickAddTask: () => ({createNewTask: vi.fn()})}))
vi.mock('@/composables/useProjects', () => ({useProjects: () => ({projects: {}})}))
vi.mock('@/stores/auth', () => ({useAuthStore: () => ({settings: {frontend_settings: {default_task_relation_type: 'related'}}})}))
vi.mock('@/message', () => ({success: vi.fn(), error: vi.fn()}))
vi.mock('@/helpers/playPop', () => ({playPopSound: vi.fn()}))
vi.mock('vue-router', () => ({useRoute: () => ({name: 'task.detail', fullPath: '/tasks/42'})}))
import RelatedTasks from '@/components/tasks/partials/RelatedTasks.vue'

describe('typed relation choices and saved defaults', () => {
	it('covers every registry descriptor exactly once, including inverse, role, strength and picker metadata', () => {
		expect(Object.keys(relationChoices).sort()).toEqual(descriptors.map(d => d.kind).sort())
		for (const {kind, concern, role, strength, inverse, offered_in_picker} of descriptors) {
			expect(relationChoices[kind], kind).toEqual(expect.objectContaining({kind, concern, role, inverse, offered_in_picker}))
			expect(relationChoices[kind].strength, kind).toBe(strength)
		}
	})

	it('generated writable kinds exactly match registry descriptors', () => {
		const generated = readFileSync(resolve('src/client/generated/types.gen.ts'), 'utf8')
		const declarations = [...generated.matchAll(/export type TaskRelationWritable = \{([\s\S]*?)\n\};/g)]
		expect(declarations).toHaveLength(1)
		const properties = [...declarations[0][1].matchAll(/\brelation_kind\??:\s*([^;]+);/g)]
		expect(properties).toHaveLength(1)
		const union = properties[0][1]
		expect(union).toMatch(/^'[^']+'(?:\s*\|\s*'[^']+')*$/)
		const kinds = [...union.matchAll(/'([^']+)'/g)].map(match => match[1])
		expect(kinds.sort()).toEqual(descriptors.map(descriptor => descriptor.kind).sort())
	})

	it.each(descriptors.filter(d => d.offered_in_picker))('preserves saved $kind as its concern/relative role without rewriting it', descriptor => {
		const settings = Object.freeze({default_task_relation_type: descriptor.kind})
		expect(pickerChoiceForDefault(settings.default_task_relation_type)).toEqual(relationChoices[descriptor.kind])
		expect(pickerChoiceForDefault(settings.default_task_relation_type)).toMatchObject({
			kind: descriptor.kind, concern: descriptor.concern, role: descriptor.role,
		})
		expect(settings.default_task_relation_type).toBe(descriptor.kind)
	})

	it.each(['copiedfrom', 'copiedto', 'future-kind'])('uses related fallback for saved %s without altering the saved preference', saved => {
		const settings = Object.freeze({default_task_relation_type: saved})
		expect(pickerChoiceForDefault(saved)).toMatchObject({kind: 'related', offered_in_picker: true})
		expect(settings.default_task_relation_type).toBe(saved)
	})

	it('preserves an arbitrary persisted kind as unclassified without making it writable', () => {
		expect(relationDisplay('future-kind')).toMatchObject({kind: 'future-kind', role: 'unclassified', writable: false})
		expect(relationDisplay('related')).toMatchObject({kind: 'related', writable: true})
		expect(Object.hasOwn(relationChoices, 'future-kind')).toBe(false)
	})
})

function mountRelations(editEnabled = true, unknown = false, realSearch = false) {
	const parent = {id: 7, title: 'First readable parent'}
	const second = {id: 8, title: 'Second readable parent'}
	return shallowMount(RelatedTasks, {
		attachTo: realSearch ? document.body : undefined,
		props: {taskId: 42, projectId: 1, editEnabled, initialRelatedTasks: realSearch ? {} : {parenttask: [parent, second]}},
		attrs: {relations: {
			hierarchy: [parent, second].map(t => ({other_task_id: t.id, relation_kind: 'parenttask', role: 'parent'})),
			dependency: [], duplication: [], lineage: [],
			association: unknown ? [{other_task_id: 7, relation_kind: 'future-kind', role: 'unclassified'}] : [],
		}},
		global: {
			plugins: [createI18n({legacy: false, locale: 'en', messages: {en}}), [VueQueryPlugin, {queryClient: new QueryClient({defaultOptions: {queries: {retry: false}}})}]],
			stubs: {Multiselect: !realSearch, CustomTransition: {template: '<div><slot /></div>'}, BaseButton: false, Icon: true, Modal: true, RouterLink: {template: '<a><slot /></a>'}, XButton: {template: '<button><slot /></button>'}},
			directives: {tooltip: {}, focus: {}},
		},
	})
}

describe('RelatedTasks concern display', () => {
	it('renders five named concern sections and both readable parents from shallow headers', () => {
		const wrapper = mountRelations()
		try {
			for (const name of ['Hierarchy', 'Dependencies', 'Duplication', 'Lineage', 'Association']) {
				expect(wrapper.find(`[aria-label="${name}"]`).exists(), name).toBe(true)
			}
			expect(wrapper.text()).toContain('First readable parent')
			expect(wrapper.text()).toContain('Second readable parent')
		} finally { wrapper.unmount() }
	})

	it('labels unknown persisted references safely while keeping the original string', () => {
		const wrapper = mountRelations(true, true)
		try {
			expect(wrapper.text()).toContain('Unclassified relation')
			expect(wrapper.text()).toContain('future-kind')
			expect(wrapper.text()).toContain('First readable parent')
		} finally { wrapper.unmount() }
	})

	it('exposes parent creation only for a writable base, with the same readable fixture', () => {
		const writable = mountRelations()
		const readonly = mountRelations(false)
		try {
			expect(writable.text()).toContain('Add parent')
			expect(readonly.text()).not.toContain('Add parent')
			expect(readonly.text()).toContain('First readable parent')
		} finally { writable.unmount(); readonly.unmount() }
	})
})


describe('RelatedTasks selection and submission', () => {
	it.each(['suggestion click', 'exact-title Enter'])('submits the selected existing target after %s', async interaction => {
		createRelation.mockClear()
		const wrapper = mountRelations(true, false, true)
		try {
			const input = wrapper.find<HTMLInputElement>('input[role="combobox"]')
			input.element.focus()
			await new Promise(resolve => setTimeout(resolve, 30))
			await flushPromises()
			const choice = wrapper.find<HTMLButtonElement>('[aria-label="Association"] button')
			choice.element.focus()
			await choice.trigger('click')
			await new Promise(resolve => setTimeout(resolve, 30))
			expect(input.attributes('aria-expanded')).toBe('true')
			expect(document.activeElement).toBe(input.element)
			if (interaction === 'exact-title Enter') {
				await input.setValue('Suggestion 12')
				await input.trigger('keyup', {key: 'a'})
				await new Promise(resolve => setTimeout(resolve, 250))
				await flushPromises()
				await input.trigger('keyup', {key: 'Enter'})
			} else {
				const option = wrapper.find<HTMLButtonElement>('.search-result-button:not(.is-create-option)')
				await option.trigger('mousedown')
				option.element.focus()
				await option.trigger('mouseup')
				await option.trigger('click')
			}
			await wrapper.findAll('button').find(button => button.text() === 'Add a New Task Relation')!.trigger('click')
			await flushPromises()
			expect(createRelation).toHaveBeenCalledWith({path: {task: 42}, body: {other_task_id: 112, relation_kind: 'related'}})
		} finally { wrapper.unmount() }
	})
})
