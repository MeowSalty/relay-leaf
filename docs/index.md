---
layout: home

hero:
  name: RelayLeaf
  text: 轻量、可控的原生 AI API 网关
  tagline: 单文件 Go 服务内嵌中文管理台，面向自部署场景提供多上游原生协议转发、精细路由、动态健康分层、观测诊断与 Starlark 可编程策略。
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
  - title: 原生协议轻量转发
    details: 默认不做跨协议重写与消息重构，直接承接 OpenAI、Anthropic、Gemini 三大原生协议族的 20 条无状态操作与 4 条本地合成模型发现接口，支持流式 SSE 与二进制响应透传。
  - title: 单二进制与双数据库支持
    details: Go 单进程交付数据面、管理 API 与内嵌中文管理界面（/admin/），运行时无 Node 依赖；默认内置纯 Go SQLite，也支持接入 PostgreSQL。
  - title: 精细模型治理与独立出口
    details: 支持公开模型映射、Models.dev 目录辅助、上游模型自动发现与筛选、三态原生模型直通，以及按上游绑定的独立 HTTP/HTTPS/SOCKS5 出站代理与强制直连。
  - title: 粘性会话与受控故障转移
    details: 提供客户会话软粘性与 OpenAI Responses 严格引用追踪、分错误类型重试规则、单次尝试超时、SSE 保活、动态健康档位分层及分级自动隔离。
  - title: Starlark 进程内可编程策略
    details: 无需修改网关源码即可编写受沙箱和预算约束的 Starlark 脚本，支持有序多策略挂接、请求清理、预提交响应修复、动态隔离与会话级恢复记忆。
  - title: 客观观测与安全脱敏
    details: 异步记录请求与尝试时间线、Token 用量、TTFB / TTFT / 耗时分位与多维统计；运维日志与可选诊断文本全程自动脱敏，默认不保存请求正文或敏感密钥。
---

<div class="rl-home-summary">

## 常用文档入口

| 目标 | 推荐阅读 |
| --- | --- |
| 了解项目定位、设计原则与适用边界 | [介绍与定位](/guide/introduction) |
| 5 分钟完成构建、管理员初始化与首个上游接入 | [快速开始](/guide/quick-start) |
| 查阅全部 CLI 命令、环境变量、PostgreSQL 与日志配置 | [部署与运维](/guide/deployment) |
| 理解上游、凭据认证继承、请求配置与发布生效机制 | [核心概念与配置](/guide/concepts) |
| 配置模型映射、软粘性、超时、重试规则与动态健康分层 | [路由、粘性与故障转移](/guide/routing) |
| 编写 Starlark 策略脚本（清理、修复、重试、隔离、记忆） | [Starlark 策略脚本](/policies/) |
| 查看全部数据面端点、认证载体与管理 API 概览 | [数据面原生接口](/reference/data-plane) · [管理 API 概览](/reference/management-api) |

</div>
