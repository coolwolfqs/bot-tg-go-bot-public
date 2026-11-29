import { createRouter, createWebHashHistory } from 'vue-router'
import { extraRoutes } from './extensions'

export const consoleRoutes = [
  {
    path: '/',
    name: 'overview',
    component: () => import('./modules/overview/OverviewView.vue'),
    meta: { title: '总览', kicker: '实时态势与遥测', icon: 'dashboard', live: true },
  },
  {
    path: '/groups',
    name: 'groups',
    component: () => import('./modules/groups/GroupsView.vue'),
    meta: { title: '群组', kicker: '群组清单与统一策略', icon: 'groups' },
  },
  {
    path: '/rules',
    name: 'rules',
    component: () => import('./modules/rules/RulesView.vue'),
    meta: { title: '规则', kicker: '拦截词表与豁免白名单', icon: 'words', keepAlive: true },
  },
  {
    path: '/audit',
    name: 'audit',
    component: () => import('./modules/audit/AuditView.vue'),
    meta: { title: '审计', kicker: '实时日志与申诉分析', icon: 'logs', live: true },
  },
  {
    path: '/calibration',
    name: 'calibration',
    component: () => import('./modules/calibration/CalibrationView.vue'),
    meta: { title: '调优', kicker: '接入向导、MECE 标注与回放门槛', icon: 'whitelist' },
  },
  {
    path: '/system',
    name: 'system',
    component: () => import('./modules/system/SystemView.vue'),
    meta: { title: '系统', kicker: '模型、Agent 与运维文档', icon: 'settings', keepAlive: true },
  },
]

const legacyRedirects = [
  ...extraRoutes,
  { path: '/settings', redirect: '/groups' },
  { path: '/words', redirect: { path: '/rules', query: { tab: 'words' } } },
  { path: '/whitelist', redirect: { path: '/rules', query: { tab: 'whitelist' } } },
  { path: '/logs', redirect: { path: '/audit', query: { tab: 'logs' } } },
  { path: '/appeals', redirect: { path: '/audit', query: { tab: 'appeals' } } },
  { path: '/model', redirect: { path: '/system', query: { tab: 'models' } } },
  { path: '/agent', redirect: { path: '/system', query: { tab: 'agent' } } },
  { path: '/setup', redirect: { path: '/calibration', query: { tab: 'setup' } } },
  { path: '/docs', redirect: { path: '/system', query: { tab: 'ops' } } },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

export const keepAliveComponentNames = ['RulesView', 'SystemView']

export default createRouter({
  history: createWebHashHistory(),
  routes: [...consoleRoutes, ...legacyRedirects],
})
