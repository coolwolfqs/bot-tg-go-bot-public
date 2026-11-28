import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import AutoImport from 'unplugin-auto-import/vite'
import Components from 'unplugin-vue-components/vite'
import { ElementPlusResolver } from 'unplugin-vue-components/resolvers'

// B-4：Warning 曾出现在 Model.vue 的告警条但不在白名单里（基线渲染为未知元素）。
// 视图层已改为显式 import，这里仍补上白名单作为兜底，避免同类回归。
const elementIconNames = new Set(['ArrowRight','ChatDotRound','CircleCheck','CircleCheckFilled','Connection','DataAnalysis','Delete','Download','EditPen','InfoFilled','List','Lock','MagicStick','Notebook','Plus','Promotion','Refresh','Search','SetUp','Tools','Upload','Warning'])
const ElementIconResolver = name => elementIconNames.has(name) ? { name, from: '@element-plus/icons-vue' } : undefined

export default defineConfig({
  plugins: [
    vue(),
    AutoImport({ imports: ['vue'], resolvers: [ElementPlusResolver()] }),
    Components({ resolvers: [ElementPlusResolver({ importStyle: 'css' }), ElementIconResolver] }),
  ],
  server: {
    port: 5188,
    proxy: {
      '/api': 'http://127.0.0.1:8099',
    },
  },
  build: {
    outDir: 'dist',
    chunkSizeWarningLimit: 500,
  },
})
