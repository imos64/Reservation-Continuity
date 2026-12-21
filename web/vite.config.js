import { defineConfig } from 'vite'

// Match the same-origin /v1 routing used by the ingress.
const proxy = { '/v1': process.env.RC_API_ORIGIN || 'http://127.0.0.1:8080' }

export default defineConfig({
  server: { host: '127.0.0.1', strictPort: true, proxy },
  preview: { host: '127.0.0.1', strictPort: true, proxy },
})
