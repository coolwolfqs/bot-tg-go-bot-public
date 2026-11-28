# Third-party notices

The MIT license in `LICENSE` applies only to original code in this repository. Third-party code and packages remain under their own licenses. The lockfiles are retained so the resolved dependency graph can be audited and reproduced.

## Go

### Telegram Bot API

- Module: `github.com/go-telegram-bot-api/telegram-bot-api/v5`
- Upstream: <https://github.com/go-telegram-bot-api/telegram-bot-api>
- License: MIT
- Copyright: Syfaro
- License text: [`third_party/tgbotapi/LICENSE.txt`](third_party/tgbotapi/LICENSE.txt)

The repository includes a small local fork, referenced through the `replace` directive in `go.mod`, to preserve the Bot API fields required by this project. The upstream license and attribution remain in the fork directory.

## Dashboard direct dependencies

The dashboard uses the following direct packages. Their package metadata and resolved versions are recorded in `dashboard/package.json` and `dashboard/package-lock.json`.

| Package | License | Source |
| --- | --- | --- |
| Vue | MIT | <https://github.com/vuejs/core> |
| Vue Router | MIT | <https://github.com/vuejs/router> |
| Pinia | MIT | <https://github.com/vuejs/pinia> |
| Element Plus | MIT | <https://github.com/element-plus/element-plus> |
| `@element-plus/icons-vue` | MIT | <https://github.com/element-plus/element-plus> |
| Axios | MIT | <https://github.com/axios/axios> |
| ECharts | Apache-2.0 | <https://github.com/apache/echarts> |
| Mermaid | MIT | <https://github.com/mermaid-js/mermaid> |
| marked | MIT | <https://github.com/markedjs/marked> |
| Express | MIT | <https://github.com/expressjs/express> |
| Vite | MIT | <https://github.com/vitejs/vite> |
| `@vitejs/plugin-vue` | MIT | <https://github.com/vitejs/vite-plugin-vue> |

Transitive packages are not relicensed by this project. When distributing an installed dependency tree or a generated bundle, retain the license and notice information supplied by the relevant package managers and upstream projects.
