# relay-leaf 管理界面

- 页面从同源 /admin/ 加载，调用[共享管理 API](../api/management.md)。服务端负责授权和结果判定。界面区分持久保存、运行生效和提交未知，未知创建由管理员查询核实后决定是否重试。
- 使用 React 19、TypeScript 5.9、Vite 7、Tailwind CSS 4、TanStack Router 和 Query。组件源代码随仓库维护，确认框使用 Radix 无头组件，图标使用 Lucide。项目依赖的确切版本见 pnpm-lock.yaml。
- 开发需 Node.js 20.19 或 22.12 以上兼容版本及 pnpm 10.34.5。在本目录运行 pnpm install --frozen-lockfile、pnpm run dev 或 pnpm run build。开发服务器将管理 API 代理到 http://127.0.0.1:8080，可通过 RELAY_LEAF_DEV_BACKEND 指定后端。
- Vite 构建产物写入 dist/。发布构建将静态文件嵌入 Go 服务，运行时使用 Go 服务提供的同源静态入口。源码和锁文件纳入版本管理，node_modules/、dist/ 与 .vite/ 可由构建重建。
- 使用中文界面和语义色 token。列表和编辑页分开，保留键盘焦点和窄屏可读性。秘密材料仅在明确请求或新建结果中显示，维持在当前页面内。
