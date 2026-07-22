# OLM bundle、catalog、部署与升级演示

本项目按 Operator SDK v1.42 的 bundle 流程实现 Memcached Operator，并使用 file-based catalog（FBC）完成 OLM 安装和 `v0.0.1 -> v0.0.2` 自动升级。镜像位于 Docker Hub 的 `rune32bit` 命名空间。

## 产物与职责

| 产物 | 当前镜像 | 职责 |
|---|---|---|
| Operator | `docker.io/rune32bit/memcached-operator:v0.0.1`、`v0.0.2` | 运行控制器，维护 Memcached Deployment 和 `status.nodes` |
| Bundle | `docker.io/rune32bit/memcached-operator-bundle:v0.0.1`、`v0.0.2` | OLM 安装单元，包含 CSV、CRD、RBAC 和元数据 |
| Catalog | `docker.io/rune32bit/memcached-operator-catalog:v0.0.1` | 通过 gRPC 向 OLM 发布 stable channel 中的两个版本 |

Bundle 的三个入口分别是：

- `bundle/manifests/`：当前版本的 CSV、CRD 和随 CSV 安装的资源。
- `bundle/metadata/annotations.yaml`：包格式、channel 和默认 channel 声明。
- `bundle.Dockerfile`：把纯 YAML bundle 封装成 OCI 镜像。

FBC 源数据位于 `catalog/`：`package.yaml` 声明 package，`bundles.yaml` 保存从两个 bundle 镜像渲染的内容，`channel.yaml` 声明 stable 升级图。catalog 镜像由 `catalog.Dockerfile` 构建，项目不使用已废弃的 SQLite index。

## 从源码制作介质

以下命令在项目根目录执行。若容器构建阶段无法直接访问 Go 模块代理，可按本机代理情况设置 `CONTAINER_BUILD_ARGS`；普通联网环境无需设置。

### 制作 v0.0.1

```bash
make docker-build docker-push VERSION=0.0.1 \
  IMG=docker.io/rune32bit/memcached-operator:v0.0.1

make bundle VERSION=0.0.1 \
  IMG=docker.io/rune32bit/memcached-operator:v0.0.1
make bundle-build bundle-push VERSION=0.0.1 \
  BUNDLE_IMG=docker.io/rune32bit/memcached-operator-bundle:v0.0.1

make opm
bin/opm validate catalog
make catalog-build catalog-push \
  CATALOG_IMG=docker.io/rune32bit/memcached-operator-catalog:v0.0.1
```

`catalog/` 已保存 v0.0.1 和 v0.0.2 的完整 FBC，不需要重复执行 `opm init` 或 `opm render`。

### 制作 v0.0.2

仓库当前默认 `VERSION=0.0.2`，CSV 的 `spec.replaces` 为 `memcached-operator.v0.0.1`。

```bash
make docker-build docker-push
make bundle
operator-sdk bundle validate ./bundle
make bundle-build bundle-push
make catalog-build catalog-push
```

如果从新的 bundle 重建 FBC，流程是：

```bash
bin/opm init memcached-operator --default-channel=stable --output yaml \
  > catalog/package.yaml
bin/opm render \
  docker.io/rune32bit/memcached-operator-bundle:v0.0.1 \
  docker.io/rune32bit/memcached-operator-bundle:v0.0.2 \
  --output yaml > catalog/bundles.yaml
bin/opm validate catalog
```

还需在 `catalog/channel.yaml` 中按顺序维护两个 entry，并让 v0.0.2 entry 的 `replaces` 指向 v0.0.1。

## 部署和观察 OLM 链路

```bash
kubectl apply -f deploy/olm/catalogsource.yaml
kubectl apply -f deploy/olm/operator.yaml

kubectl get catalogsource memcached-operator-catalog -n olm
kubectl get packagemanifest memcached-operator
kubectl get subscription,installplan,csv -n memcached-demo
```

此集群的 `olm` namespace 执行 Pod Security `restricted`，所以 CatalogSource 明确设置了 `grpcPodConfig.securityContextConfig: restricted`。

安装链路如下：

```text
CatalogSource -> PackageManifest -> Subscription -> InstallPlan -> CSV -> Operator Deployment
```

创建并验证 operand：

```bash
kubectl apply -n memcached-demo -f config/samples/cache_v1alpha1_memcached.yaml
kubectl wait --for=condition=Available deployment/memcached-sample \
  -n memcached-demo --timeout=300s
kubectl get memcached memcached-sample -n memcached-demo -o yaml
kubectl get pods -n memcached-demo
```

`spec.size: 3` 应产生 3 个 Memcached Pod，Pod 名称应出现在 `status.nodes`。

## 自动升级

CatalogSource 每 30 秒轮询固定的 catalog tag。推送包含 v0.0.2 的 catalog 后，无需修改 Subscription：

1. CatalogSource 发现 catalog 镜像 digest 变化并滚动 catalog Pod。
2. stable channel 头部变为 v0.0.2。
3. Subscription 自动生成新的、已批准的 InstallPlan。
4. v0.0.2 CSV 替换 v0.0.1，Operator Deployment 更新到 v0.0.2。
5. 已有 Memcached CR 和 3 个 operand Pod 继续运行。

验证命令：

```bash
kubectl get subscription,installplan,csv -n memcached-demo
kubectl get deployment memcached-operator-controller-manager -n memcached-demo \
  -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
```

## OLM 组件分工

- `catalog-operator` 连接 CatalogSource，解析 Subscription，求解版本和依赖，创建 InstallPlan，并把 bundle 中声明的资源交付到集群。
- `olm-operator` 驱动 CSV 生命周期，检查 CRD/RBAC 等要求，并按 CSV install strategy 管理 Operator Deployment。
- `packageserver` 把 catalog 内容聚合成只读的 PackageManifest API，供 `kubectl` 和控制台查询；它不是安装执行器。

## 任意 Kubebuilder Operator 接入清单

- 项目具有标准 `config/` kustomize 布局和 operator-sdk/kubebuilder Makefile，可用 `make bundle` 生成安装单元。
- 在 `config/manifests/bases/*.clusterserviceversion.yaml` 维护 display name、description、provider、maintainer、minKubeVersion、installModes 和 upgrade replaces/skipRange。
- 在 Go 控制器的 `+kubebuilder:rbac` markers 中完整声明权限，并运行 `make manifests`；生成的 RBAC 会汇入 CSV。
- 为每个 served GVK 核对 CRD schema、status subresource、CSV owned CRD 和示例 CR；多 CRD 时每个 owned/required CRD 都必须准确。
- 多版本 CRD 需要明确 served/storage 版本与 conversion 策略，升级时保持存量对象可读，并避免删除仍被 bundle 使用的 API。
- Webhook 项目需要把 webhook definition 汇入 CSV。由 OLM 管理服务和证书时，不要同时启用 cert-manager 注入，且要验证 conversion/admission webhook 的升级顺序。
- 明确 Operator 的安装范围。CSV installModes、OperatorGroup target namespaces 和控制器实际 watch scope 必须一致。
- 每个发布版本使用不可混淆的 Operator/Bundle tag；CSV `spec.version`、`metadata.name`、`spec.replaces` 和 FBC channel graph 必须一致。
- 发布前执行 `make test`、`make bundle`、`operator-sdk bundle validate ./bundle`、`opm validate catalog`，再在 OLM 集群验证 InstallPlan、CSV 和真实 CR。
