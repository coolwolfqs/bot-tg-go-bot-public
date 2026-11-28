import { defineStore } from 'pinia'
import { api } from '../api'

export const useAuthStore = defineStore('auth', {
  state: () => ({ checking: true, required: true, authenticated: false }),
  actions: {
    async check() {
      this.checking = true
      try { Object.assign(this, await api.authStatus()) }
      catch { this.required = true; this.authenticated = false }
      finally { this.checking = false }
    },
    async login(token) {
      await api.login(token)
      this.required = true
      this.authenticated = true
      this.checking = false
    },
    async logout() {
      try { await api.logout() } finally { this.required = true; this.authenticated = false; this.checking = false }
    },
  },
})
