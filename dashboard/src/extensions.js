// 统一主干控制台扩展：注册「决策策略」Tab、/decision-engine 路由及版本化策略发布接口。
import DecisionEnginePane from './modules/system/DecisionEnginePane.vue'

export const systemTabs = [
  {
    value: 'decision',
    label: '决策策略',
    component: DecisionEnginePane,
    insertAfter: 'models',
  },
]

export const extraRoutes = [
  {
    path: '/decision-engine',
    redirect: { path: '/system', query: { tab: 'decision' } },
  },
]

export function createExtraApi(http, invalidateGetCache) {
  return {
    effectiveSettings: () => http.get('/settings/effective').then(r => r.data),
    publishSettings: (data) =>
      http.post('/settings/publish', data).then(r => {
        invalidateGetCache(['/overview', '/runtime', '/performance', '/metrics', '/settings'])
        return r.data
      }),
  }
}
