import { createApi, fetchBaseQuery } from '@reduxjs/toolkit/query/react'
import type { Order, SearchResponse } from '../types'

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

export const foodApi = createApi({
  reducerPath: 'foodApi',
  baseQuery: fetchBaseQuery({ baseUrl: '/', prepareHeaders: headers => { const token = localStorage.getItem('crave:access-token'); if (token) headers.set('Authorization', 'Bearer ' + token); return headers } }),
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