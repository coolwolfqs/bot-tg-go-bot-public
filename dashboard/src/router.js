import { createRouter, createWebHashHistory } from 'vue-router'

const routes = [
  { path: '/', name: 'overview', component: () => import('./views/Overview.vue'), meta: { title: '总览', icon: 'Odometer', group: '运行' } },
  { path: '/agent', name: 'agent', component: () => import('./views/Agent.vue'), meta: { title: 'Agent服务', icon: 'ChatDotRound', group: '运行' } },
  { path: '/setup', name: 'setup', component: () => import('./views/Setup.vue'), meta: { title: '首次接入', icon: 'Connection', group: '配置' } },
  { path: '/logs', name: 'logs', component: () => import('./views/Logs.vue'), meta: { title: '运行日志', icon: 'Document', group: '运行' } },
  { path: '/groups', name: 'groups', component: () => import('./views/Groups.vue'), meta: { title: '群组管理', icon: 'OfficeBuilding', group: '配置' } },
  { path: '/words', name: 'words', component: () => import('./views/Words.vue'), meta: { title: '审核词表', icon: 'Collection', group: '配置' } },
  { path: '/whitelist', name: 'whitelist', component: () => import('./views/Whitelist.vue'), meta: { title: '全局白名单', icon: 'CircleCheck', group: '配置' } },
  { path: '/model', name: 'model', component: () => import('./views/Model.vue'), meta: { title: '模型配置', icon: 'Cpu', group: '配置' } },
  { path: '/settings', name: 'settings', component: () => import('./views/Settings.vue'), meta: { title: '设置中心', icon: 'SetUp', group: '配置' } },
  { path: '/docs', name: 'docs', component: () => import('./views/Docs.vue'), meta: { title: '规则文档', icon: 'Notebook', group: '参考' } },
]

export default createRouter({
  history: createWebHashHistory(),
  routes,
})
