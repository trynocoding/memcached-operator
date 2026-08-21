# 从零理解 Ginkgo：为 Kubernetes Operator 建立可信的 E2E 测试

本文从当前 Memcached Operator 的真实控制链路出发，目标不是让你记住一组 DSL，而是让你能为复杂 Operator 设计可隔离、可诊断、可扩展的端到端测试。

学习过程中，我们会回答这些问题：

1. Ginkgo、Gomega 和 Go 原生 `testing` 分别负责什么？
2. `Describe`、`Context`、`It` 到底是在何时执行？
3. `BeforeSuite`、`BeforeAll`、`BeforeEach` 和 `DeferCleanup` 如何选择？
4. 为什么 Operator 测试应该大量使用 `Eventually`，却不该随手 `time.Sleep`？
5. envtest 已经启动了 API Server，为什么仍不算 E2E？
6. 一个 Memcached CR 创建成功，能证明控制器正确吗？
7. `Ordered` 和 `Serial` 有什么本质区别？
8. 为什么每个 spec 仍应独立，即使 Ginkgo 支持有序执行？
9. 如何验证扩缩容、自愈、OwnerReference、status 和删除语义？
10. 测试失败后，如何保留足以定位问题的证据？
11. 如何用 Label、报告和超时把套件接入 CI？
12. 将这套方法迁移到多控制器、Webhook、Leader Election 和 OLM 升级时，应如何分层？

## 本文的环境与证据边界

本文在 2026-08-21 对当前工作区进行了实际验证：

- Go 1.26.3；
- Ginkgo v2.22.0、Gomega v1.36.1；
- 单元/集成测试使用 Kubernetes 1.33 envtest 资产；
- E2E runner 使用 Kind v0.32.0，本次默认节点为 Kubernetes v1.36.1；
- Operator 镜像由当前源码构建，没有复用远端发布镜像；
- E2E 使用临时 kubeconfig 和独立 Kind 集群，没有修改宿主当前的真实集群上下文；
- 四个 E2E spec 实际通过，临时 Kind 集群已删除；
- 本套件验证直接部署 Operator 后的控制循环，不包含 OLM 安装、CSV 升级、Webhook、Leader Election 切换和多节点故障。

一句话结论：Ginkgo 负责组织和运行“行为规格”，Gomega 负责断言；Operator E2E 的关键不是 DSL，而是在真实 Kubernetes 控制面和节点上反复观察“声明状态经过控制器最终收敛为运行状态”。

```text
当前源码
   ↓ 构建并加载镜像
临时 Kind 集群
   ↓ 安装 CRD、RBAC、Manager
创建 Memcached CR
   ↓ Reconcile
Deployment → ReplicaSet → Pod
   ↓ 再次 Reconcile
status.nodes
   ↓ 注入扩缩容、漂移、删除
观察恢复、级联删除和诊断证据
```

## 1. Ginkgo 并没有替换 Go testing

Ginkgo 仍然运行在 Go 的 `testing` 基础设施上。每个测试 package 通常只有一个普通入口，其职责关系是：

```text
Go TestE2E 入口
  → 把 Gomega 断言失败交给 Ginkgo
  → 以 testing.T 启动名为 Memcached Operator E2E Suite 的 suite
```

三者的职责可以这样记：

| 组件 | 职责 | 当前项目中的例子 |
| --- | --- | --- |
| `testing` | Go 工具链入口、package 测试进程、退出码 | `go test` 能发现 `TestE2E` |
| Ginkgo | spec 树、生命周期、随机化、过滤、并行、报告 | `Describe`、`It`、`BeforeAll`、Label |
| Gomega | 同步和异步断言 | `Expect`、`Eventually`、`Consistently` |

因此 `go test` 和 `ginkgo` CLI 都能启动 suite。项目使用与 `go.mod` 完全相同版本的 Ginkgo CLI，是因为 CLI 额外提供 Label 过滤、进度报告、JUnit/JSON 报告等能力。不要在 CI 中随手安装 `latest` CLI，否则 CLI 与库版本可能漂移。

## 2. 最重要的心智模型：先建树，再运行

下面的 DSL 结构看起来像嵌套测试，实际分两个阶段：

```text
Describe Memcached
  声明变量 name
  BeforeEach: name = case-a
  It creates a Deployment: 断言 name 等于 case-a
```

第一阶段是构建 spec 树。`Describe`、`Context` 的闭包会被调用，用来注册节点；这里应只声明变量和测试结构，不应创建 Kubernetes 对象、发网络请求或依赖执行顺序。

第二阶段才是运行。Ginkgo 选择一个 spec 后，按生命周期执行 setup、`It` 和 cleanup。上例的时间线是：

```text
BeforeEach → It → AfterEach / DeferCleanup
```

常见错误是在 `Describe` 中直接执行 `kubectl`。这会发生在 suite 建树时，不属于某个 spec，失败报告和清理语义都会变差。

## 3. 一个 spec 是一个可以独立判断的行为

`Describe` 描述对象，`Context` 描述条件，`It` 描述可验证行为。例如：

```text
Describe: Memcached reconciliation
  Context: when spec.size is two
    It: eventually runs two Pods
      准备输入 → 执行动作 → 观察结果
```

好的 `It` 名称表达用户可见行为，不表达内部函数名。复杂 Operator 可以用下面的句式：

```text
when <输入或故障条件>, it <最终可观察结果>
```

例如：

- 当用户扩大副本数时，最终运行相同数量的 Ready Pod；
- 当子 Deployment 被误删时，控制器重新创建并恢复 OwnerReference；
- 当外部依赖不可达时，Status Condition 进入明确的失败状态且不会热循环；
- 当 Leader Pod 被删除时，只剩一个新 Leader 继续写状态。

不要把“创建 CR”“等待 Deployment”“检查 status”拆成三个互相依赖的 `It`。第二个 spec 不应要求第一个先成功。当前 suite 的生命周期验证放在同一个 `It` 中，其他自愈场景各自创建不同名称的 CR。

## 4. 生命周期节点如何选择

| 节点 | 运行频率 | 适合放什么 |
| --- | --- | --- |
| `BeforeSuite` | 每个 suite 一次 | 构建并向 Kind 加载当前 Operator 镜像 |
| `BeforeAll` | 一个 Ordered 容器一次 | 安装 CRD/RBAC/Manager、创建共享测试 namespace |
| `BeforeEach` | 每个 spec 之前 | 创建该 spec 独占的 CR、client、fixture |
| `AfterEach` | 每个 spec 之后 | 通用清理；失败时采集日志和 Event |
| `DeferCleanup` | 在注册它的作用域结束时 | 紧贴资源创建位置注册反向清理 |
| `AfterAll` | Ordered 容器结束时 | 卸载共享 Operator 和 namespace |
| `AfterSuite` | suite 结束时 | 极少使用；全局外部资源清理 |

推荐把清理写在资源创建旁边：

```text
创建 Memcached(name, size=2)
立即登记 DeferCleanup: 删除同一个 Memcached(name)
```

这样即使中途某个断言失败，清理仍会运行。外层 runner 还必须有第二道保险：shell `trap` 在编译失败、`BeforeSuite` 失败或进程退出时删除它创建的 Kind 集群。suite 内清理和进程外清理解决的是不同失败面，不能互相替代。

## 5. Expect、Eventually 和 Consistently

### Expect：检查当前事实

`Expect` 不等待，适合验证刚刚完成且应立即成立的操作，例如 API patch 请求返回成功，或 patch 的响应中 replicas 确实是 1。

```text
执行 patch: replicas = 1
Expect: 请求没有错误
Expect: patch 响应中的 replicas 立即等于 1
```

### Eventually：等待最终一致

Operator、Deployment Controller、Scheduler、Kubelet 和镜像运行不是一个事务。API 写入成功后，它们会分别异步推进状态，所以必须轮询可观察事实：

```text
Eventually 重复执行整组观察：
  Deployment spec.replicas == 2
  Deployment availableReplicas == 2
  列出 operand Pods
  读取 Memcached status
  status.nodes 与 Pod 名称集合相同
直到整组成功或超时
```

把相关观察放进接收 `Gomega` 的函数中，整组断言会一起重试。不要先等待 Deployment，再对 status 做一次性的 `Expect`；两个控制循环可能还没有同时收敛。

### Consistently：证明一段时间内没有发生坏事

它适合证明稳定性，例如非 Leader 在 20 秒内没有写入，或无关 CR 更新没有触发目标 Deployment rollout。它不适合替代 Eventually，因为“目前没变化”不能证明“以后会收敛”。

### 为什么不能使用 time.Sleep

`Sleep(30s)` 只证明等待了 30 秒：快环境浪费时间，慢环境仍会失败，而且失败时不知道卡在哪一层。`Eventually` 每次读取实际状态，超时时能输出最后一次不满足的断言。Ginkgo 的进度轮询还会显示正在执行哪个节点和 goroutine 堆栈。

## 6. SpecTimeout 为什么要求 Context

本项目第一次真实执行曾在 suite 建树时失败：给 `It` 加了 `SpecTimeout`，回调却没有接收 context。正确结构是：

```text
It converges
  回调接收 SpecContext
  把 context 继续传给 client 或子进程
  SpecTimeout = 5 分钟
```

原因不是语法偏好。超时发生后，Ginkgo 需要取消 context 才能中断节点。没有可取消的回调，`SpecTimeout` 只能成为一个无法兑现的承诺。对于 `kubectl` 子进程，复杂项目应进一步使用 `exec.CommandContext`，让取消真正传到进程。

注意三层超时的区别：

- `Eventually` timeout：某个收敛条件允许等待多久；
- `SpecTimeout`：整个行为场景最多执行多久；
- CLI `--timeout`：整个 suite 最多执行多久。

内层应短于外层，避免一个失控命令吃掉整个 CI 时间。

## 7. envtest 为什么不是 E2E

当前项目执行：

```bash
GOFLAGS=-mod=readonly make test
```

它会启动真实 API Server 和 etcd，并直接调用 Reconcile。这比 fake client 更接近 Kubernetes API 语义，但 envtest 没有 Deployment Controller、Scheduler、Kubelet、容器运行时和真实 Pod。

| 层次 | 能证明 | 不能证明 |
| --- | --- | --- |
| 纯单元/fake client | 分支、对象构造、错误处理 | API 默认化、冲突、真实 watch |
| envtest | CRD、API CRUD/status、Reconcile 与真实 API 行为 | Deployment rollout、Pod Ready、镜像、网络 |
| Kind E2E | 镜像启动、RBAC、控制器链路、Pod 与垃圾回收 | 生产多节点、真实云服务、OLM 升级 |
| 专项系统 E2E | OLM、Webhook、HA、存储/云依赖、升级和故障 | 仍不自动等于生产容量或 SLO |

测试金字塔不是“只保留 E2E”。多数分支应在快速单元/envtest 中验证；少量高价值用户旅程进入 Kind；升级、HA 和外部系统再进入更昂贵的专项流水线。

## 8. 当前 E2E 到底验证了什么

直接运行：

```bash
GOFLAGS=-mod=readonly make test-e2e
```

runner 会完成：创建临时 kubeconfig、创建独占 Kind 集群、预载 Operator 和 Memcached 镜像、运行 Ginkgo、生成报告，并在成功或失败时删除集群。首次运行需要拉取 Kind 节点镜像和构建 Operator，之后会利用本机缓存。

当前四个 spec 的证据链如下：

| Label | 输入/故障 | 观察到的结果 |
| --- | --- | --- |
| `smoke` | 安装当前源码构建的 Manager | Manager Deployment Available=1 |
| `reconcile,lifecycle` | size 1→2，再删除 CR | Deployment/Pod/status 一致，OwnerReference 正确，删除后子资源消失 |
| `reconcile,resilience` | 人工把 replicas 2 改成 1 | API 确实接受漂移，Operator 又恢复为 2 且 Pod/status 收敛 |
| `reconcile,resilience` | 人工删除子 Deployment | 同名但不同 UID 的 Deployment 被重建并恢复运行 |

这里刻意没有把下面这些“看起来像成功”的现象当成充分证据：

- CR `kubectl apply` 成功，只能证明 API 接受对象；
- Deployment `spec.replicas=2`，不能证明有两个可用 Pod；
- 两个 Pod Ready，不能证明 CR 的 status 已更新；
- 新 Deployment 出现，不能证明它由 CR 控制；
- 删除 CR 返回成功，不能证明垃圾回收已经删除子资源；
- 漂移后最终是 2，若未先确认 patch 响应为 1，就不能证明故障真的注入过。

## 9. Ordered、Serial 与并行化

`Ordered` 保证同一个容器内的 spec 按声明顺序、在同一个 Ginkgo 进程上执行。`Serial` 保证这些 spec 不会和其他 spec 并行运行。它们不是同一个概念。

当前 suite 共享一次 Operator 安装，因此外层使用 `Ordered, Serial` 来支持 `BeforeAll/AfterAll`。它还使用 `ContinueOnFailure`：只要共享安装成功，一个业务 spec 失败不会阻止后续独立场景收集更多证据。

但不要因为有 `Ordered` 就编写依赖链。复杂项目的推荐演进是：

1. 共享只读的 Operator 安装；
2. 每个 spec 使用唯一 CR 名和 namespace；
3. 每个 spec 自己创建、清理状态；
4. 去掉不必要的 `Serial`；
5. 使用 `ginkgo -p` 分发 spec；
6. 共享集群创建用 `SynchronizedBeforeSuite`，worker namespace 带 `GinkgoParallelProcess()` 后缀。

只要两个 spec 会修改同一个 CR、ClusterRoleBinding、外部账户或固定端口，就还不能安全并行。

## 10. Label、随机化和报告

只跑安装烟测：

```bash
E2E_LABEL_FILTER=smoke make test-e2e
```

只跑控制循环，排除故障注入：

```bash
E2E_LABEL_FILTER='reconcile && !resilience' make test-e2e
```

默认启用 `--randomize-all`。随机化不是为了制造不稳定，而是主动暴露 spec 间的状态污染和顺序依赖。失败输出会给出 Random Seed；复现时可把该 seed 传给 Ginkgo CLI。

每次运行在 `artifacts/e2e` 生成：

- JUnit 报告，供 CI 测试页面展示；
- Ginkgo JSON 报告，保留 spec、Label、时间线和失败细节；
- 失败时导出的 Kind 节点、Kubernetes 组件与容器日志。

失败诊断遵循下面的顺序：

```text
断言最后看到什么
       ↓
CR / Deployment / Pod 当前状态
       ↓
namespace Event
       ↓
Operator 日志
       ↓
Kind 节点与控制面日志
```

当前项目第二次实际调试遇到 operand `ImagePullBackOff`：Kind 节点内的 `127.0.0.1` 代理并不是宿主代理。runner 因此预先在宿主准备单平台镜像，加载到每个 Kind 节点，再以工作负载实际使用的镜像名注册。这个案例说明，Pod Pending 是运行环境证据，不能误判为 Reconcile 逻辑失败。

## 11. 调试时保留集群

默认永远清理一次性集群。需要现场排查时可以显式保留：

```bash
E2E_KEEP_CLUSTER=true make test-e2e
```

runner 会打印临时 kubeconfig 路径。完成调查后，按输出的集群名和 kubeconfig 精确删除；不要对未确认名称的 Kind 集群执行批量删除。保留模式是人工调试开关，不应在 CI 中开启。

如果本机已经存在同名 Kind 集群，runner 会拒绝复用，避免把别人的集群误当成自己创建并在退出时删除。可以为并发任务指定不同名称：

```bash
KIND_CLUSTER=memcached-operator-e2e-02 make test-e2e
```

## 12. 迁移到复杂 Operator 的场景矩阵

先按风险建矩阵，再写 DSL。一个通用矩阵如下：

| 风险面 | 最小高价值场景 | 主要证据 |
| --- | --- | --- |
| API 契约 | 默认值、非法字段、版本转换 | API 返回、最终对象、Webhook 日志 |
| 正常 Reconcile | 创建、更新、幂等、删除 | 子资源、OwnerReference、Status Condition |
| 漂移修复 | 手工修改/删除托管对象 | 注入已生效，随后恢复声明状态 |
| 错误与重试 | 依赖不可达、权限拒绝、冲突 | Condition、Event、requeue/backoff、无热循环 |
| Finalizer | 外部清理成功与失败 | 删除时间戳、finalizer、外部资源状态 |
| Leader Election | 删除 Leader、网络隔离 | 单写者、新 Leader、无重复副作用 |
| Webhook | 默认化、校验、证书轮换 | admission 响应、最终对象、证书状态 |
| 升级 | CRD/Manager/OLM 从旧版到新版 | 存量 CR、数据、CSV/InstallPlan、回滚边界 |
| 可观测性 | 成功/失败路径指标和 Trace | 低基数指标、错误 span、关联 ID |
| 安全 | namespace/cluster scope RBAC、PSS | Forbidden/Allowed、审计或 Event |

每个场景都先回答五个问题：

1. 用户声明了什么？
2. 注入的唯一变量或故障是什么？
3. 哪个 API 状态证明注入真的发生？
4. 最终收敛要同时观察哪些对象？
5. 失败时最少需要保存哪些证据？

### 推荐的代码组织

随着 suite 增长，可分为四层：

```text
spec：只表达行为步骤和断言意图
fixture/builder：构造 CR 与依赖对象
client/helper：类型化 CRUD、Eventually 观察、诊断采集
environment：Kind、镜像、安装、报告、清理
```

helper 中的断言使用 `ExpectWithOffset` 或 `EventuallyWithOffset`，这样失败位置指向调用它的 spec，而不是 helper 内部。对复杂状态优先使用 controller-runtime typed client，而不是解析脆弱的表格输出；命令行仍适合安装、故障注入和收集人类可读证据。

### 不要用重试掩盖 flake

`FlakeAttempts` 只适合已知、暂时无法消除且有跟踪项的问题。首先检查：

- 资源名或 namespace 是否冲突；
- 是否等待了错误的状态层；
- selector 是否会选中旧 Pod；
- 测试是否依赖 spec 顺序；
- 镜像、DNS、证书和外部服务是否未固定；
- cleanup 是否在失败路径真正执行；
- 超时是否覆盖了最坏但正常的收敛时间。

提高 timeout 可以容纳合理慢环境，却不能修复错误观察条件。

## 13. 从零排障顺序

当某个 E2E 超时时，按以下顺序缩小范围：

1. 看 Ginkgo 时间线：最后一个 `By` 是哪一步，最后一个断言实际值是什么；
2. 确认临时 kubeconfig 和 cluster name，避免看错集群；
3. 查 CR 的 generation、status 和 Condition，区分声明与控制器反馈；
4. 查 Deployment 的 spec、availableReplicas、OwnerReference 和 UID；
5. 查 Pod phase、container state、Ready condition 和 Event；
6. 查 Operator 日志中对应 namespace/name 的 Reconcile；
7. 只有前面无法解释时，再看 Kind 节点、CNI、runtime 或控制面日志；
8. 修复后重新运行完整场景，不能用故障前输出证明修复后已经通过。

常见映射：

| 现象 | 优先检查 | 典型含义 |
| --- | --- | --- |
| CR 存在但没有 Deployment | Operator Ready、RBAC、Reconcile 日志 | 控制器未运行或创建失败 |
| Deployment 正确但 Pod Pending | Event、调度、镜像、PSS | 已越过 Operator 逻辑层 |
| Pod Ready 但 status 旧 | watch/requeue、status RBAC、冲突 | 状态控制循环未收敛 |
| 删除子资源后不重建 | Owner watch、Reconcile 是否触发 | watch/owner 配置问题 |
| 删除 CR 后子资源残留 | OwnerReference、finalizer、GC | 所有权或清理语义问题 |

## 最后的答案

Ginkgo 是测试框架还是断言库？
→ Ginkgo 是行为规格的组织与运行框架；断言主要由 Gomega 提供，两者仍建立在 Go testing 上。

Operator 测试最核心的写法是什么？
→ 用 `Eventually` 观察一组最终一致状态，并让每个 spec 独立创建、注入、验证和清理自己的资源。

有 envtest 还需要 Kind 吗？
→ 需要。envtest 没有真实 Pod 生命周期；Kind 才覆盖从 Manager 镜像到 Kubelet/容器的链路。

什么时候使用 Ordered？
→ 共享昂贵 setup 或确实需要一个连续工作流时使用；不要把它当成允许 spec 相互依赖的默认工具。

什么时候可以并行？
→ 当每个 worker 的 namespace、名称、端口、外部账户和故障注入都隔离后，再启用 `-p`。

如何判断一个 E2E 可信？
→ 它既证明故障或输入真的生效，也证明多个相关状态最终一致，还能在失败时留下可复现证据并清理自己创建的环境。

> 最值得带到复杂 Operator 项目里的心智模型是：测试一个控制器，不是检查某次函数调用，而是向真实 API 声明意图，确认故障输入，持续观察所有权、运行状态和业务状态如何收敛，并验证删除、重试和自愈边界。

## 参考资料

- [Ginkgo 官方文档](https://onsi.github.io/ginkgo/)
- [Gomega 官方文档](https://onsi.github.io/gomega/)

## 交付状态

- 已验证：envtest 全部通过；隔离 Kind 中 4/4 Ginkgo E2E spec 通过；Operator/operand 镜像真实运行；成功后 Kind 集群删除。
- 仅校验：Label 过滤入口、保留集群开关、跨架构镜像准备逻辑经过 shell/静态校验。
- 未执行：Ginkgo 并行模式、多节点 Kind、OLM 升级、Webhook、Leader Election、外部依赖故障。
- 已清理：本次创建的临时 Kind 集群与 kubeconfig；测试 namespace 随集群一并删除。
