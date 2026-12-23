import { defineConfig } from 'vitepress'

const rawBase = process.env.VITEPRESS_BASE?.trim() || '/'
const base = rawBase.endsWith('/') ? rawBase : `${rawBase}/`
const basePrefix = base === '/' ? '' : base.slice(0, -1)
const ogImageUrl = 'https://meowsalty.github.io/relay-leaf/social-preview.png'

export default defineConfig({
  lang: 'zh-CN',
  title: 'RelayLeaf',
  description: '轻量、可控的单实例原生 AI API 网关',
  base,
  cleanUrls: true,
  srcExclude: ['AGENTS.md'],

  head: [
    ['link', { rel: 'icon', type: 'image/svg+xml', href: `${basePrefix}/favicon.svg` }],
    ['meta', { name: 'theme-color', media: '(prefers-color-scheme: light)', content: '#f6f5f1' }],
    ['meta', { name: 'theme-color', media: '(prefers-color-scheme: dark)', content: '#121210' }],
    ['meta', { property: 'og:type', content: 'website' }],
    ['meta', { property: 'og:title', content: 'RelayLeaf' }],
    ['meta', { property: 'og:description', content: '轻量、可控的单实例原生 AI API 网关' }],
    ['meta', { property: 'og:image', content: ogImageUrl }],
    ['meta', { name: 'twitter:card', content: 'summary_large_image' }],
    ['meta', { name: 'twitter:image', content: ogImageUrl }],
  ],

  markdown: {
    lineNumbers: false,
  },

  themeConfig: {
    logo: {
      light: '/logo-light.svg',
      dark: '/logo-dark.svg',
      alt: 'RelayLeaf',
    },
    siteTitle: 'RelayLeaf',

    nav: [
      { text: '指南', link: '/guide/introduction', activeMatch: '^/guide/' },
      { text: '策略脚本', link: '/policies/', activeMatch: '^/policies/' },
      { text: '接口参考', link: '/reference/data-plane', activeMatch: '^/reference/' },
      { text: '开发与维护', link: '/development/contributing', activeMatch: '^/development/' },
    ],

    sidebar: [
      {
        text: '使用指南',
        items: [
          { text: '介绍与定位', link: '/guide/introduction' },
          { text: '快速开始', link: '/guide/quick-start' },
          { text: '部署与运维', link: '/guide/deployment' },
          { text: '核心概念与配置', link: '/guide/concepts' },
          { text: '路由、粘性与故障转移', link: '/guide/routing' },
          { text: '用量与观测诊断', link: '/guide/observability' },
        ],
      },
      {
        text: 'Starlark 策略脚本',
        items: [
          { text: '策略入门与执行边界', link: '/policies/' },
          { text: '生命周期与 API 参考', link: '/policies/reference' },
          { text: '常见策略示例', link: '/policies/examples' },
        ],
      },
      {
        text: '接口参考',
        items: [
          { text: '数据面原生接口', link: '/reference/data-plane' },
          { text: '管理 API 概览', link: '/reference/management-api' },
        ],
      },
      {
        text: '开发与维护',
        items: [
          { text: '本地开发与文档协作', link: '/development/contributing' },
        ],
      },
    ],

    socialLinks: [
      { icon: 'github', link: 'https://github.com/MeowSalty/relay-leaf' },
    ],
    editLink: {
      pattern: 'https://github.com/MeowSalty/relay-leaf/edit/main/docs/:path',
      text: '在 GitHub 上编辑此页',
    },

    search: {
      provider: 'local',
      options: {
        translations: {
          button: {
            buttonText: '搜索文档',
            buttonAriaLabel: '搜索文档',
          },
          modal: {
            noResultsText: '未找到相关内容',
            resetButtonTitle: '清空查询',
            displayDetails: '显示详细列表',
            footer: {
              selectText: '选择',
              navigateText: '切换',
              closeText: '关闭',
            },
          },
        },
      },
    },

    outline: {
      level: [2, 3],
      label: '本页目录',
    },

    docFooter: {
      prev: '上一页',
      next: '下一页',
    },

    darkModeSwitchLabel: '外观',
    lightModeSwitchTitle: '切换到浅色模式',
    darkModeSwitchTitle: '切换到深色模式',
    sidebarMenuLabel: '目录',
    returnToTopLabel: '回到顶部',
    langMenuLabel: '语言',

    notFound: {
      title: '页面不存在',
      quote: '当前访问的文档路径不存在或已移动。',
      linkLabel: '返回首页',
      linkText: '返回首页',
    },

    footer: {
      message: 'RelayLeaf — 单实例原生 AI API 网关 · 基于 <a href="https://github.com/MeowSalty/relay-leaf/blob/main/LICENSE" target="_blank" rel="noreferrer">Apache-2.0 许可证</a> 开源',
      copyright: '由 VitePress 构建',
    },
  },
})
