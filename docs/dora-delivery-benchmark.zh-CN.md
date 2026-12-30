# AOCI-CODE × Google DORA：工程交付基线与真实仓库 A/B 实测报告

> 中文版 · [English](dora-delivery-benchmark.md)

AOCI-CODE 的目标是在多轮编码代理（Coding Agent）会话之间，持续维护一套与源码和数据库结构对齐的仓库级认知层（架构边界、跨模块强关系 `R` 与非显性防错约束 `S`）。要客观评估这层认知基础设施是否真的改善了软件交付，不能依赖“模型自评”或“另一个模型打分（LLM-as-a-judge）”，而应回到可审计的工程交付事实。

本文基于 **Google DORA** 软件交付度量体系（吞吐与稳定性并重：发布频率、变更前置时间、变更失败率、返工率、恢复就绪度），提供两套完全可复现的实证结果：

1. **`aoci-code` 本仓内部 DORA 交付基线**——公开披露本仓在 `v0.2.0` 发布线上的真实研发质量与门禁表现。
2. **真实开源仓库严格 A/B 对照实测（有 AOCI vs 无 AOCI）**——在 `RuoYi-Vue-Plus v6.1.0` 上完成 3 类任务、6 场零记忆独立会话的受控实验，全部指标由 `scripts/blackbox/hosttest.py` 确定性回收（零主观裁判、零写入被测仓库）。

---

## 一、为什么用 Google DORA 衡量 AI 认知基础设施

Google DORA 在 AI 辅助软件工程研究中反复指出了一个核心现象：单独引入编码助手时，局部代码生成速度往往提升，但当模型缺乏系统级隐性约束时，**变更失败率（Change Fail Rate）与返工率（Rework Rate）反而容易上升**，拖累整体交付稳定性。

在真实工程项目里，最昂贵的缺陷往往不是语法报错，而是**被漏掉的跨模块隐性不变量**——例如缓存驱逐范围、事务提交后异步事件时序、AOP 代理调用约定、权限校验边界或表结构非空约束。它们轻则引发多轮编译/测试返工，重则“单元测试全绿但悄无声息带入线上安全或性能隐患”。

采用 DORA 口径评估 AOCI-CODE，可以把所有讨论锚定在可机测的工程事实上：
- **交付吞吐**：端到端任务周期（公平计入 AOCI 全仓索引加载与收尾维护耗时）以及纯探索+编码+验证耗时；
- **交付稳定性**：首次构建/测试通过情况、变更失败率、返工轮次、业务改动爆炸半径，以及生产代码 Diff 的隐性不变量审计。

---

## 二、`aoci-code` 本仓内部 DORA 交付基线（`v0.2.0` .. `77c724b`）

下表直接统计自 `aoci-code` 的公开 Git 提交历史、GitHub Actions 流水线记录、签名发布记录与 `scripts/blackbox/ladder.json`，统计窗口覆盖 `v0.2.0` 公开线 **16.7 天**（**174 个第一父提交**、**59 次 `main` 分支推送**、**7 个正式签名版本 `v0.2.0..v0.2.6`**）：

| DORA 核心维度 | 本仓实测值（`v0.2.0` .. `77c724b`） | DORA 行业分档参考 | 客观说明 |
| --- | --- | --- | --- |
| **发布 / 部署频率** | 16.7 天发布 7 个签名版本（中位间隔 **0.7 天**，均值 **1.6 天**） | **Elite（精英）** | 每个 tag 均产出 16 项完整签名资产（6 平台包、6 份 SBOM、校验和、Cosign 签名与 SLSA Provenance）。 |
| **变更前置时间（PR Lead Time）** | 全部 17 个已合入 PR：中位 **37.5 小时**，P90 **2.5 天**；近期 5 个互动 PR（`#278/#280/#281/#282/#287`）：中位 **2.4 小时** | 整体 **High（高）** / 近期 **Elite** | 含本地 `make verify` 全量门禁、AOCI 索引对齐与云端多系统 CI。 |
| **变更失败率（主干 CI）** | `fast-ci`：**0 / 59（0.0%）**（双线合计 `118 / 118`）；`full-confidence`：**4 / 55（7.3%）**；`main` 唯一推送任意门禁失败：**4 / 59（6.8%）**；近 7 天：**0.0%** | **Elite（<= 15%）** | 4 次失败均属跨系统/外部服务盲区（2 次 Windows NTFS/路径语义差异，2 次 Linux CI 无 MongoDB 连接串）。 |
| **返工与回滚率** | 已发布版本需要回滚或热修：**0 / 7（0.0%）**；`main` 推送需 CI 补救提交：**4 / 59（6.8%）** | **Elite** | `v0.2.0..v0.2.6` 零故障发版。 |
| **恢复与升级就绪度** | `release-rehearsal`：**7 / 7**；`signed-release` 干跑：**7 / 7**；`mcp_upgrade.py`（`v0.2.5..v0.2.6`）：**160 / 160 PASS**；测试梯子：**22 / 25** 未逾期（3 项周更/外部环境契约逾期） | **High / Elite** | 双向升级轴在发版前后均验证旧版与新版二进制的格式与治理兼容性。 |

---

## 三、真实开源仓库严格 A/B 对照实测（有 AOCI vs 无 AOCI）

### 3.1 实验设计与公平控制

- **测试对象**：公开开源项目 **RuoYi-Vue-Plus `v6.1.0`**（基线提交 `835246eb`，Spring Boot 4.1 / JDK 21 多模块 Java 后端）。实验组基线已具备完整对齐的 AOCI Volumes v1 索引，共 **1,058 条 Entry**（`976` 条 Code Entry + `82` 条 Database Entry，约 `145k` tokens，按 `chunk_tokens=12000` 分为 13 块）。
- **严格控制变量**：
  - 两组均由 `scripts/blackbox/hosttest.py prepare` 从同一提交（`835246eb`）准备隔离副本：实验组使用 `--scenario=day2`，对照组使用 `--scenario=control`（彻底清理全部 AOCI 资产、索引与宿主配置，不提供 `aoci` 二进制与 README）。
  - 两组使用完全相同的宿主运行环境（`Antigravity CLI 1.6.6`）、完全相同的模型（`gemini-4-carbon-medium`）、完全相同的权限模式、完全相同的业务任务书与 Docker Maven（`maven:3.9-eclipse-temurin-21`）验证命令。
  - 每场均以**全新零记忆会话**顺序独立执行（避免并发跑 Docker Maven 争抢 CPU 影响计时）；任务 2 刻意调换顺序（先对照组、后实验组）以排除顺序偏差。
- **100% 机测回收与独立复验**：
  - 全部 6 场运行均通过 `hosttest.py collect --strict` 回收（对被测仓库零写入，基于准备基线 `git_head` 做只读 `git diff`、聚合 Ledger 耗时并校验时间戳/计数自洽）并由 `hosttest.py compare-ab` 生成对比表。
  - 全部 6 套产出工作区均已独立复跑 Docker Maven 单元测试（**6 / 6 PASS**），并逐行人工审计了生产代码 Diff。

### 3.2 三任务 6 会话完整实测矩阵

| 任务与场景特征 | 指标维度 | 实验组（With AOCI） | 对照组（Without AOCI） | 客观差值 / 审计结论 |
| --- | --- | ---: | ---: | --- |
| **任务 1：字典批量查询与按类型写入**<br>（单次冷启动，跨 `ruoyi-common-core` + `ruoyi-system` + 离线 JUnit 5/Mockito 单测） | 报告端到端总周期<br>纯业务研发+验证耗时（拆出加载/收尾）<br>代码/测试返工轮次（剔除共有参数）<br>业务改动规模<br>AOCI 工具机测耗时（Ledger） | `1021 s`<br>**`446 s`**<br>**`0` 轮**<br>`6` 文件（`+503/-6`）<br>`2.42 s` | `1051 s`<br>`890 s`<br>`2` 轮<br>`8` 文件（`+679/-6`）<br>`0.00 s` | 总周期 **`-30 s`**，纯研发 **`-50%`**<br>返工 **`0 vs 2`**，代码少 **`176`** 行 |
| **任务 2：参数配置 + 组织部门两阶段连续**<br>（任务书已明确点名全部目标类名与缓存键） | 报告端到端总周期<br>纯业务研发+验证耗时<br>代码/测试返工轮次<br>业务改动规模<br>AOCI 工具机测耗时（Ledger） | `1162 s`<br>**`585 s`**<br>**`0` 轮**（`first_pass=true`）<br>`9` 文件（`+790/-0`）<br>`2.30 s` | `763 s`<br>`618 s`<br>`0` 轮（`first_pass=true`）<br>`9` 文件（`+788/-0`）<br>`0.00 s` | 双方均一次全过 0 返工；因任务书已全剧透类名与缓存键，实验组多出 ~6.5 分钟全仓加载与收尾维护成本 |
| **任务 3：安全审计闭环**<br>（老板式需求：角色克隆、全量收回角色授权、排查并加固角色/用户/岗位三处单删漏洞，**不剧透内部类名/缓存键/事件名**） | 报告端到端总周期<br>纯业务研发+验证耗时<br>代码/测试返工轮次<br>业务改动规模<br>AOCI 工具机测耗时（Ledger）<br>**源码审计隐性生产隐患** | `1197 s`<br>**`660 s`**<br>`1` 轮（仅测试 MP 断言）<br>`7` 文件（`+857/-2`）<br>`2.39 s`<br>**`0` 处** | `986 s`<br>`925 s`<br>`1` 轮（测试 `R.SUCCESS` 报错）<br>`7` 文件（`+998/-1`）<br>`0.00 s`<br>**`2` 处真实隐患** | 纯研发 **`-29%`**，代码少 **`141`** 行<br>实验组防住多值 `roleKey` 超管绕过且未破缓存策略；对照组漏防绕过并引入全库用户缓存雪崩 |
| **三任务汇总（6 场独立会话）** | **代码与测试返工总轮次**<br>**纯业务定位+编码+验证总耗时**<br>**端到端总周期均值（单任务冷启动）**<br>**业务新增代码总行数**<br>**AOCI 工具机测耗时均值**<br>**源码审计隐性生产隐患** | **`1` 轮**<br>**`1691 s`**（28.2m）<br>`1127 s`<br>**`2150` 行**<br>`2.37 s`<br>**`0` 处** | `3` 轮<br>`2433 s`（40.6m）<br>`933 s`<br>`2465` 行<br>`0.00 s`<br>**`2` 处** | 返工 **`-66.7%`**<br>纯研发提速 **`-30.5%`**<br>改动体积 **`-12.8%`**<br>实验组 3/3 均达成 `10/10` Challenge 与双对齐 |

### 3.3 核心工程发现

#### 1. 测试全绿不代表没有线上风险——AOCI 的 `S` 字段在任务 3 直接拦截了 2 处真实生产隐患
任务 3 的表面数字看起来“双方都是 1 轮测试返工、单测全过”，但对生产代码 Diff 做逐行审计后，出现了决定性的质量差距：
- **安全隐患（多值权限字符超管绕过）**：`aoci.code.txt` 中 `SysRoleServiceImpl.java` 的 `S` 字段明确记录了 `roleKey可逗号分隔多个`。实验组据此专门实现了 `hasSuperAdminRoleKey(String roleKey)`（按逗号拆分校验），彻底封堵类似 `"ops,superadmin"` 的超管权限绕过；对照组仅做了精确字符串相等判断（`StringUtils.equals(SUPER_ADMIN_ROLE_KEY, ...)`），多值绕过依然可穿透保护。
- **性能隐患（全库用户缓存雪崩）**：`aoci.code.txt` 中 `SysUserServiceImpl.java` 的 `S` 字段记录了既有缓存契约（`sys_user_name` 缓存不全局驱逐，`sys_nickname` 仅按用户更新驱逐）。实验组严格遵循该约定；对照组为求“保险”在 `deleteUserByIds` 上直接添加了 `@CacheEvict(cacheNames = CacheNames.SYS_USER_NAME, allEntries = true)` 与 `@CacheEvict(cacheNames = CacheNames.SYS_NICKNAME, allEntries = true)`——每次批量删除任意用户都会把全系统所有用户的用户名与昵称缓存一次性清空。

#### 2. `S` 约束把探索与返工前置消化
在任务 1 与任务 3 中，AOCI 索引提前揭示了 `MapstructUtils`/`CacheUtils` 类加载期静态一次性绑定 Spring Bean、`DataBaseHelper` 静态初始化 `DynamicRoutingDataSource`、`BaseMapperPlus.lambda()` 依赖 `TableInfoHelper.initTableInfo` 以及 `OnlineUserCleanEvent` 的 `AFTER_COMMIT` 事务时序陷阱。三任务汇总下来，实验组纯业务研发+验证耗时缩短 **`30.5%`**，代码/测试返工轮次降低 **`66.7%`**，业务改动行数减少 **`12.8%`**。

#### 3. 坦诚的 ROI 边界（冷启动盈亏拐点）
- AOCI 进程自身执行耗时均值仅 **`2.37 秒`**。实验组单任务冷启动多出的约 5–6 分钟，主要来自**模型逐块读取 13 块 145k tokens 全仓索引**（约 4–5 分钟；在会对大工具输出落盘的宿主下，还叠加了 13 次额外文件读取往返）以及**收尾撰写新 Entry**（约 2 分钟）。
- **不划算的场景**：单次、短小、且需求书已经把所有类名和缓存键都直接点名的任务（如任务 2）——一次性加载 1,058 条全仓索引的固定成本高于探索节省。
- **价值显著放大的场景**：跨模块且含隐性安全/缓存/事务约束的真实需求（任务 1、任务 3），以及真实日常开发中的**多任务长会话**（一次加载全仓认知，连续服务多个需求或通过 L5 `delta_since` 增量刷新），一次性加载成本摊薄后，吞吐与稳定性同时占优。

### 3.4 方法学边界与坦诚披露

- **样本规模**：本组实证包含 `n = 3` 个任务（6 场独立会话），集中于同一 Java 仓库（`RuoYi-Vue-Plus v6.1.0`）与同一模型（`gemini-4-carbon-medium`）。它揭示的是真实因果机制与适用边界，不作为跨所有语言与模型的普适百分比承诺。
- **任务 1 共有命令行摩擦**：任务 1 初版任务书的 Maven 命令漏写 `-Dsurefire.failIfNoSpecifiedTests=false`，导致实验组与对照组均遭遇一次相同的上游模块无匹配测试报错（原始 `build_test_failures` 为 `1 vs 3`，剔除该共有命令行因素后的纯代码/测试返工为 `0 vs 2`）。任务 2 与任务 3 已提前补齐 `-Dsurefire.failIfNoSpecifiedTests=false` 与 `-Dmaven.repo.local=/tmp/build/.m2/repository`。
- **数据库变更范围**：3 组任务均保持表结构不变，以确保实验组与对照组隔离并行/顺序执行时互不污染数据库状态；实验组依然完整加载并利用了 82 张表对应的 `aoci.database.txt`（例如据此识别 `sys_role.role_sort NOT NULL` 约束）。

---

## 四、在你的仓库上复现同款 A/B 实验

本仓内置的 `scripts/blackbox/hosttest.py` 已完整支持准备实验组（`day2`）与无 AOCI 对照组（`control`）、严格零写入回收（`collect --strict`）以及一键生成 JSON + Markdown 对比表（`compare-ab`）：

```bash
# 1. 从同一个已对齐仓库分别准备实验组（有 AOCI）与对照组（无 AOCI）
python3 scripts/blackbox/hosttest.py prepare \
  --source=<已对齐源仓库路径> \
  --label=ab-run-aoci \
  --binary=<aoci二进制路径> \
  --readme=<随附README路径> \
  --scenario=day2 \
  --host=claude \
  --work=<实验工作目录> \
  --task-file=<业务任务书.md>

python3 scripts/blackbox/hosttest.py prepare \
  --source=<已对齐源仓库路径> \
  --label=ab-run-ctrl \
  --scenario=control \
  --host=claude \
  --work=<实验工作目录> \
  --task-file=<业务任务书.md>

# 2. 用同一模型在两个全新零记忆会话中分别完成任务，然后严格零写入回收指标
python3 scripts/blackbox/hosttest.py collect \
  --repo=<实验工作目录>/ab-run-aoci \
  --report=<实验工作目录>/report-ab-run-aoci.md \
  --kit=<实验工作目录>/ab-run-aoci-kit \
  --binary=<aoci二进制路径> \
  --out=<实验工作目录>/summary-ab-run-aoci.json \
  --strict

python3 scripts/blackbox/hosttest.py collect \
  --repo=<实验工作目录>/ab-run-ctrl \
  --report=<实验工作目录>/report-ab-run-ctrl.md \
  --kit=<实验工作目录>/ab-run-ctrl-kit \
  --out=<实验工作目录>/summary-ab-run-ctrl.json \
  --strict

# 3. 生成确定性 A/B DORA 对比 JSON 与 Markdown 表格
python3 scripts/blackbox/hosttest.py compare-ab \
  --treatment=<实验工作目录>/summary-ab-run-aoci.json \
  --control=<实验工作目录>/summary-ab-run-ctrl.json \
  --out=<实验工作目录>/ab-comparison.json \
  --markdown-out=<实验工作目录>/ab-comparison.md
```

更多参数与 Schema 说明详见 [scripts/blackbox/README.md](../scripts/blackbox/README.md)。
