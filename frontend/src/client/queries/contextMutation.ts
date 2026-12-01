import {mutationOptions, type QueryClient, type QueryKey, type MutationFunctionContext} from '@tanstack/vue-query'
import {
	assertClientRequestContext,
	captureClientRequestContext,
	isClientRequestContextCurrent,
	isRequestContextAbort,
	type ClientRequestContext,
} from '@/client/requestContext'
import {error, success} from '@/message'

type Invocation<TPrepared, TOptimistic> = {
	request: ClientRequestContext
	previous: [QueryKey, unknown][]
	optimistic: TOptimistic
	prepared: TPrepared
	writeStarted: boolean
	writeSucceeded: boolean
	settled: boolean
}

export function contextMutationOptions<TData, TInput, TOptimistic = undefined, TPrepared = undefined>(options: {
	prepare?: (input: TInput, context: {request: ClientRequestContext, client: QueryClient}) => Promise<TPrepared>
	mutationFn: (input: TInput, context: {request: ClientRequestContext, client: QueryClient, prepared: TPrepared}) => Promise<TData>
	onPreparedSettled?: (prepared: TPrepared, input: TInput, context: {request: ClientRequestContext, client: QueryClient}) => Promise<unknown>
	optimistic?: {
		queryKeys: (input: TInput, client: QueryClient) => readonly QueryKey[]
		update: (input: TInput, client: QueryClient) => TOptimistic
	}
	onSuccess?: (data: TData, input: TInput, client: QueryClient, optimistic: TOptimistic) => void
	onSettled?: (input: TInput, client: QueryClient, optimistic: TOptimistic) => Promise<unknown>
	successMessage?: (data: TData, input: TInput) => string | undefined
	toastError?: (input: TInput) => boolean
}) {
	// TanStack passes one function-context object throughout each execute invocation.
	// Key by that object, never by variables or options shared by concurrent mutations.
	const invocations = new WeakMap<MutationFunctionContext, Invocation<TPrepared, TOptimistic>>()
	return mutationOptions({
		onMutate: async (input: TInput, context) => {
			const invocation: Invocation<TPrepared, TOptimistic> = {
				request: captureClientRequestContext(), previous: [],
				optimistic: undefined as TOptimistic, prepared: undefined as TPrepared, writeStarted: false,
				writeSucceeded: false, settled: false,
			}
			invocations.set(context, invocation)
			const {client} = context
			const {request} = invocation
			if (options.prepare) invocation.prepared = await options.prepare(input, {request, client})
			assertClientRequestContext(request)
			if (options.optimistic) {
				const queryKeys = options.optimistic.queryKeys(input, client)
				await Promise.all(queryKeys.map(queryKey => client.cancelQueries({queryKey})))
				assertClientRequestContext(request)
				invocation.previous = queryKeys.flatMap(queryKey => client.getQueriesData({queryKey}))
				invocation.optimistic = options.optimistic.update(input, client)
			}
			return invocation
		},
		mutationFn: async (input: TInput, context) => {
			const {client} = context
			const invocation = invocations.get(context)!
			const {request} = invocation
			assertClientRequestContext(request)
			invocation.writeStarted = true
			const data = await options.mutationFn(input, {request, client, prepared: invocation.prepared})
			invocation.writeSucceeded = true
			assertClientRequestContext(request)
			return data
		},
		onSuccess: (data, input, context, {client}) => {
			assertClientRequestContext(context.request)
			options.onSuccess?.(data, input, client, context.optimistic)
			const message = options.successMessage?.(data, input)
			if (message) success({message})
		},
		onError: (cause, input, returnedContext, functionContext) => {
			const context = returnedContext ?? invocations.get(functionContext)
			const {client} = functionContext
			if (!context || !isClientRequestContextCurrent(context.request)) return
			if (!context.writeSucceeded) {
				for (const [queryKey, previous] of context.previous) {
					if (previous !== undefined) client.setQueryData(queryKey, previous)
				}
			}
			if (!isRequestContextAbort(cause) && (options.toastError?.(input) ?? true)) error(cause)
		},
		onSettled: async (_data, cause, input, returnedContext, functionContext) => {
			const context = returnedContext ?? invocations.get(functionContext)
			const {client} = functionContext
			if (!context || context.settled || !context.writeStarted
				|| !isClientRequestContextCurrent(context.request) || isRequestContextAbort(cause)) return
			// TanStack re-enters onSettled if a success callback rejects.
			context.settled = true
			try {
				await options.onPreparedSettled?.(context.prepared, input, {request: context.request, client})
			} catch (refreshFailure) {
				if (isClientRequestContextCurrent(context.request) && !isRequestContextAbort(refreshFailure)) {
					error(refreshFailure)
				}
			}
			assertClientRequestContext(context.request)
			try {
				await options.onSettled?.(input, client, context.optimistic)
			} catch (refreshFailure) {
				if (isClientRequestContextCurrent(context.request) && !isRequestContextAbort(refreshFailure)) {
					error(refreshFailure)
				}
			}
			assertClientRequestContext(context.request)
		},
	})
}
