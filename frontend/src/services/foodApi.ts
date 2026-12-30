import { createApi, fetchBaseQuery } from '@reduxjs/toolkit/query/react'
import type { BaseQueryFn, FetchArgs, FetchBaseQueryError } from '@reduxjs/toolkit/query'
import type { Order, SearchResponse } from '../types'
import { getAccessToken, getRefreshToken, refreshAccessToken, clearSession } from './authSession'

export interface SearchParams {
  q?: string
  city?: string
  restaurant_id?: string
  type?: 'restaurant' | 'menu_item'
  cuisine?: string
  min_rating?: number
  page?: number
  page_size?: number
}
export interface OrderHistoryItem { order_id: string; restaurant_id: string; status: string; total_amount_minor: number; currency: string; created_at: string; updated_at: string }
export interface CreateOrderRequest {
  customer_id?: string
  restaurant_id: string
  items: { item_id: string; quantity: number }[]
  delivery_address: { line1: string; city: string }
  total_amount_minor: number
  currency: 'INR'
}

function generateIdempotencyKey(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  return `order-${Date.now()}-${Math.random().toString(36).slice(2)}`
}

const baseQuery = fetchBaseQuery({
  baseUrl: '/',
  prepareHeaders: headers => {
    const token = getAccessToken()
    if (token) headers.set('Authorization', 'Bearer ' + token)
    return headers
  }
})

// Silent refresh: on HTTP 401 exchange the stored refresh token for a new
// access token and retry the original request once. If the refresh fails
// (refresh token expired/revoked) the session is cleared and the 401 is
// surfaced so the app can send the user back to sign-in.
const silentRefreshBaseQuery: BaseQueryFn<string | FetchArgs, unknown, FetchBaseQueryError> = async (args, api, extraOptions) => {
  let result = await baseQuery(args, api, extraOptions)
  if (result.error && result.error.status === 401 && getRefreshToken()) {
    const newToken = await refreshAccessToken()
    if (newToken) result = await baseQuery(args, api, extraOptions)
    else { clearSession(); api.dispatch({ type: 'session/sessionExpired' }) }
  }
  return result
}

export const foodApi = createApi({
  reducerPath: 'foodApi',
  baseQuery: silentRefreshBaseQuery,
  tagTypes: ['Order'],
  endpoints: build => ({
    searchFood: build.query<SearchResponse, SearchParams>({
      query: params => ({ url: '/search-api/v1/search', params: Object.fromEntries(Object.entries(params).filter(([, value]) => value !== undefined && value !== '')) })
    }),
    createOrder: build.mutation<Order, CreateOrderRequest>({
      query: body => ({
        url: '/order-api/v1/orders', method: 'POST', body,
        headers: { 'Idempotency-Key': generateIdempotencyKey() }
      }),
      invalidatesTags: ['Order']
    }),
    getOrderHistory: build.query<{ orders: OrderHistoryItem[] }, void>({ query: () => '/order-api/v1/orders', providesTags: ['Order'] }),
    getOrder: build.query<Order, string>({
      query: id => `/order-api/v1/orders/${id}`, providesTags: ['Order']
    }),
    cancelOrder: build.mutation<Order, { id: string; reason?: string }>({
      query: ({ id, reason = 'cancelled_by_customer' }) => ({ url: `/order-api/v1/orders/${id}/cancel`, method: 'POST', body: { reason } }),
      invalidatesTags: ['Order']
    })
  })
})
export const { useSearchFoodQuery, useCreateOrderMutation, useGetOrderQuery, useGetOrderHistoryQuery, useCancelOrderMutation } = foodApi