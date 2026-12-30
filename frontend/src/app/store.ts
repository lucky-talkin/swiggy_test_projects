import { configureStore, createSlice } from '@reduxjs/toolkit'
import { setupListeners } from '@reduxjs/toolkit/query'
import { foodApi } from '../services/foodApi'
import cartReducer from '../features/cart/cartSlice'

// Flags that the stored session could no longer be refreshed (silent refresh
// failed with HTTP 401). The app watches this and returns to the sign-in page.
const sessionSlice = createSlice({
  name: 'session',
  initialState: { expired: false },
  reducers: {
    sessionExpired: state => { state.expired = true },
    sessionReset: state => { state.expired = false }
  }
})
export const { sessionExpired, sessionReset } = sessionSlice.actions

export const store = configureStore({
  reducer: { [foodApi.reducerPath]: foodApi.reducer, cart: cartReducer, session: sessionSlice.reducer },
  middleware: getDefaultMiddleware => getDefaultMiddleware().concat(foodApi.middleware)
})
setupListeners(store.dispatch)
export type RootState = ReturnType<typeof store.getState>
export type AppDispatch = typeof store.dispatch