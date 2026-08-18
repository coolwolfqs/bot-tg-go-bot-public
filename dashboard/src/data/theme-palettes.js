export const themePalettes = [
  {
    id: 'telegram',
    label: 'Telegram 默认',
    description: 'Telegram 蓝为主色，使用同色系辅助',
    swatches: ['#54B9E8', '#D94B5B', '#20B486', '#E8A326'],
  },
  {
    id: 'google',
    label: 'Google 辅助',
    description: 'Telegram 主色 + Google 四色辅助',
    swatches: ['#4285F4', '#EA4335', '#34A853', '#FBBC05'],
  },
  {
    id: 'microsoft',
    label: 'Microsoft 辅助',
    description: 'Telegram 主色 + Microsoft 四色辅助',
    swatches: ['#00A4EF', '#F25022', '#7FBA00', '#FFB900'],
  },
]

export const defaultThemePalette = themePalettes[0].id
