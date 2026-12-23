---
layout: home

hero:
  name: RelayLeaf
  text: 单文件原生 AI API 网关
  tagline: Go 单二进制内嵌中文管理台，原生透传 OpenAI / Anthropic / Gemini 请求，提供多上游路由、粘性追踪、观测诊断与 Starlark 策略扩展。
  image:
    light: /hero-light.svg
    dark: /hero-dark.svg
    alt: RelayLeaf 穿门轻叶标识
  actions:
    - theme: brand
      text: 快速开始
      link: /guide/quick-start
    - theme: alt
      text: 部署与运维
      link: /guide/deployment
    - theme: alt
      text: 数据面接口
      link: /reference/data-plane

features:
  - title: 原生协议透传
    details: 默认不做跨协议魔改，直接承接 OpenAI、Anthropic、Gemini 原生请求，支持 SSE 流式与二进制响应透传，并本地合成模型发现接口。
  - title: 单二进制与双数据库
    details: Go 单进程交付数据面、管理 API 与内嵌中文管理台（/admin/），运行时零 Node 依赖；默认纯 Go SQLite，也支持 PostgreSQL。
  - title: 模型治理与独立代理
    details: 支持上游模型自动同步、公开模型映射与原生模型直通，可按上游独立配置 HTTP/HTTPS/SOCKS5 出站代理或强制直连。
  - title: 粘性与故障转移
    details: 内置会话软粘性与 OpenAI Responses 引用追踪，配合分错误重试、超时控制、SSE 保活、动态健康分层与自动隔离。
  - title: Starlark 策略脚本
    details: 无需修改源码即可编写受沙箱和预算约束的脚本，支持请求清理、预提交响应修复、退避重试与会话级恢复记忆。
  - title: 观测与自动脱敏
    details: 异步记录请求时间线、Token 用量与 TTFB / TTFT 分位统计；日志与诊断文本全程脱敏，默认不保存请求正文。
---

<div class="rl-home-summary">

## 常用文档入口

| 目标 | 推荐阅读 |
| --- | --- |
| 了解项目定位、设计原则与适用边界 | [介绍与定位](/guide/introduction) |
| 5 分钟完成构建、管理员初始化与首个上游接入 | [快速开始](/guide/quick-start) |
| 查阅 Docker、一键安装、CLI 命令、环境变量与 PostgreSQL 配置 | [部署与运维](/guide/deployment) |
| 理解上游、凭据认证继承、请求配置与发布生效机制 | [核心概念与配置](/guide/concepts) |
| 配置模型映射、软粘性、超时、重试规则与动态健康分层 | [路由、粘性与故障转移](/guide/routing) |
| 编写 Starlark 策略脚本（清理、修复、重试、隔离、记忆） | [Starlark 策略脚本](/policies/) |
| 查看全部数据面端点、认证载体与管理 API 概览 | [数据面原生接口](/reference/data-plane) · [管理 API 概览](/reference/management-api) |

</div>
