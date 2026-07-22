# Memcached Operator 的 OLM 生成机制与 v0.0.3 升级手册

本文基于当前 `memcached-operator` 工程的实际文件、Makefile 和运行中的 OLM 对象编写，目标是回答三个问题：

1. 适配 OLM 时，哪些文件和字段由工具自动生成；
2. 这些内容基于什么输入、通过什么命令生成；
3. 如何制作并发布 v0.0.3，最后触发 OLM 从 v0.0.2 自动升级到 v0.0.3。

> 当前基线：Operator SDK v1.42.3、controller-gen v0.18.0、kustomize v5.6.0、opm v1.55.0；stable channel 当前头版本为 `memcached-operator.v0.0.2`，Subscription 使用 `installPlanApproval: Automatic`。

## 1. 先理解三种镜像和 OLM 升级链路

本工程会发布三种不同用途的镜像：

| 类型 | v0.0.3 示例 | 内容与用途 |
|---|---|---|
| Operator 镜像 | `docker.io/rune32bit/memcached-operator:v0.0.3` | 真正运行 `/manager` 的控制器镜像 |
| Bundle 镜像 | `docker.io/rune32bit/memcached-operator-bundle:v0.0.3` | 当前版本的 CSV、CRD、额外资源和 bundle 元数据 |
| Catalog 镜像 | `docker.io/rune32bit/memcached-operator-catalog:v0.0.3` | FBC 目录，包含 v0.0.1、v0.0.2、v0.0.3 及 stable channel 升级图 |

OLM 的升级链路是：

```text
CatalogSource
  -> 读取 Catalog/FBC
  -> stable channel 的头版本变为 v0.0.3
  -> Subscription 重新解析
  -> 创建 v0.0.3 InstallPlan
  -> 创建 memcached-operator.v0.0.3 CSV
  -> CSV 按 replaces 替换 v0.0.2
  -> Operator Deployment 镜像变为 v0.0.3
```

发布 Operator 或 Bundle 镜像本身不会触发升级。只有 CatalogSource 读到包含 v0.0.3 且 channel 图正确的新 Catalog 后，Subscription 才能发起升级。

## 2. 文件分层：输入、自动生成产物和人工维护文件

### 2.1 第一层：Go 源码和标记

以下文件是生成 CRD、RBAC 和部分 CSV 字段的源输入，不应把它们当作发布时生成的产物：

| 输入 | 关键内容 | 下游产物 |
|---|---|---|
| `api/v1alpha1/groupversion_info.go` | `+groupName=cache.example.com`、Go package/version | CRD 的 group/version |
| `api/v1alpha1/memcached_types.go` | Go 类型、JSON 字段、校验标记、status subresource、CSV descriptor 标记 | CRD OpenAPI schema、status subresource、CSV owned CRD descriptors |
| `internal/controller/memcached_controller.go` | `+kubebuilder:rbac` 标记 | `config/rbac/role.yaml`，随后进入 CSV permissions |

当前项目中的具体映射如下：

| 源标记或注释 | 自动生成结果 |
|---|---|
| `+kubebuilder:validation:Minimum=1` | CRD `spec.versions[].schema...spec.properties.size.minimum: 1` |
| `+kubebuilder:validation:Maximum=5` | CRD 中 `size.maximum: 5` |
| `+kubebuilder:subresource:status` | CRD `subresources.status: {}` |
| `+operator-sdk:csv:customresourcedefinitions:type=spec` | CSV `specDescriptors` 中的 `size` |
| `+operator-sdk:csv:customresourcedefinitions:type=status` | CSV `statusDescriptors` 中的 `nodes` |
| `+kubebuilder:rbac:groups=apps,resources=deployments,...` 等 | manager ClusterRole 规则，并最终成为 CSV `clusterPermissions` |

执行命令：

```bash
make manifests
make generate
```

实际展开为：

```bash
bin/controller-gen \
  rbac:roleName=manager-role crd webhook \
  paths="./..." \
  output:crd:artifacts:config=config/crd/bases

bin/controller-gen \
  object:headerFile="hack/boilerplate.go.txt" \
  paths="./..."
```

自动生成或覆盖的主要文件：

- `config/crd/bases/cache.example.com_memcacheds.yaml`：CRD；
- `config/rbac/role.yaml`：控制器的 manager ClusterRole；
- `api/v1alpha1/zz_generated.deepcopy.go`：DeepCopy 代码。

`config/rbac/memcached_admin_role.yaml`、`memcached_editor_role.yaml`、`memcached_viewer_role.yaml` 是项目脚手架创建 API 时产生的辅助角色模板。它们会作为 Kustomize 输入进入 bundle，但当前 `make manifests` 不会根据 controller 中的 RBAC 标记重新生成这三个文件。

### 2.2 第二层：Kustomize 和 CSV 基础文件

以下内容是生成 bundle 的直接输入：

| 输入文件 | 负责的内容 |
|---|---|
| `config/manifests/bases/memcached-operator.clusterserviceversion.yaml` | CSV 中需要人工维护的展示信息、安装范围、最低 Kubernetes 版本、升级前驱等 |
| `config/manifests/kustomization.yaml` | 汇总 base CSV、`config/default`、示例 CR 和 scorecard |
| `config/default/kustomization.yaml` | 汇总 CRD、RBAC、manager Deployment、metrics Service 及补丁 |
| `config/manager/manager.yaml` | Operator Deployment 的副本数、参数、探针、资源、安全上下文等 |
| `config/manager/kustomization.yaml` | 将逻辑镜像 `controller` 替换为发布用 Operator 镜像 |
| `config/samples/cache_v1alpha1_memcached.yaml` | 生成 CSV 的 `alm-examples` |
| `config/scorecard/**` | 生成 `bundle/tests/scorecard/config.yaml` |
| `PROJECT` | project name、layout、plugin 信息；SDK 用它识别项目和生成器元数据 |

生成或刷新 Kustomize OLM 基础文件的命令是：

```bash
operator-sdk generate kustomize manifests -q
```

它会创建或复用：

- `config/manifests/kustomization.yaml`；
- `config/manifests/bases/memcached-operator.clusterserviceversion.yaml`。

基础 CSV 已存在时，命令会保留其中的人工 UI 元数据。因此，基础 CSV 是“脚手架生成后人工维护的输入”，不能在每次发布时删除后盲目重建。

当前基础 CSV 中以下字段属于人工维护，Operator SDK 不会替发布者做业务判断：

- `spec.displayName`、`description`、`provider`、`maintainers`、`links`、`keywords`、`maturity`；
- `spec.installModes`；
- `spec.minKubeVersion`；
- `spec.customresourcedefinitions.owned[].displayName` 以及 descriptor 的展示内容；
- **`spec.replaces`**。

特别注意：`spec.replaces` 不会根据 `VERSION=0.0.3` 自动推导。制作 v0.0.3 前必须把基础 CSV 中的值从 `memcached-operator.v0.0.1` 改成 `memcached-operator.v0.0.2`。

### 2.3 第三层：`make bundle` 自动生成的文件和字段

当前 Makefile 的核心生成流程是：

```bash
make bundle VERSION=0.0.3 \
  IMG=docker.io/rune32bit/memcached-operator:v0.0.3
```

它依次执行：

```bash
make manifests
operator-sdk generate kustomize manifests -q

cd config/manager && \
  ../../bin/kustomize edit set image \
  controller=docker.io/rune32bit/memcached-operator:v0.0.3

bin/kustomize build config/manifests | \
  operator-sdk generate bundle \
    -q --overwrite \
    --version 0.0.3 \
    --channels=stable \
    --default-channel=stable

operator-sdk bundle validate ./bundle
```

这里有一个容易忽略的副作用：`kustomize edit set image` 会直接更新 `config/manager/kustomization.yaml` 中的 `newName` 和 `newTag`。因此该文件也是版本升级后应检查和提交的文件。

#### `bundle/manifests/memcached-operator.clusterserviceversion.yaml`

该 CSV 是自动生成文件，不应直接编辑。主要字段来源如下：

| CSV 字段 | 来源或生成规则 |
|---|---|
| `metadata.name` | package/project 名称加 `--version`，得到 `memcached-operator.v0.0.3` |
| `metadata.annotations.createdAt` | 执行 `generate bundle` 时自动写入 UTC 时间 |
| builder/layout annotations | Operator SDK 版本和 `PROJECT` layout/plugin 信息 |
| `metadata.annotations.alm-examples` | `config/samples/cache_v1alpha1_memcached.yaml` |
| `spec.version` | `--version 0.0.3` |
| `spec.replaces` | 基础 CSV；必须预先人工写成 `memcached-operator.v0.0.2` |
| display/provider/maintainer 等 UI 字段 | 基础 CSV |
| `customresourcedefinitions.owned` | 生成后的 CRD加基础 CSV 的展示/descriptor 元数据 |
| `install.spec.deployments` | Kustomize 输出中的 controller-manager Deployment |
| Deployment 容器镜像 | `IMG` 经 `kustomize edit set image` 写入 Kustomize 输出 |
| `clusterPermissions`、`permissions` | Kustomize 输出中的 ServiceAccount、Role/ClusterRole 和 Binding 关系 |

#### `bundle/manifests/` 中的其他文件

下列文件也由 `operator-sdk generate bundle` 从 Kustomize 输出收集并重写：

- `cache.example.com_memcacheds.yaml`：来自 `config/crd/bases/...`；
- metrics Service：来自 `config/default/metrics_service.yaml`；
- memcached admin/editor/viewer ClusterRole：来自 `config/rbac/`；
- metrics-reader ClusterRole：来自 `config/rbac/metrics_reader_role.yaml`。

manager Deployment 和它使用的 RBAC 不作为独立 YAML 留在 `bundle/manifests/` 中，而是被折叠进 CSV 的 `spec.install`。

#### `bundle/metadata/annotations.yaml` 和 `bundle.Dockerfile`

两者都由 `operator-sdk generate bundle --overwrite` 生成或覆盖。

| 字段/标签 | 输入 |
|---|---|
| `bundle.package.v1` | package/project 名称，即 `memcached-operator` |
| `bundle.channels.v1` | Makefile `CHANNELS`，当前为 `stable` |
| `bundle.channel.default.v1` | Makefile `DEFAULT_CHANNEL`，当前为 `stable` |
| builder/layout/scorecard 标签 | SDK 版本、项目 layout 和 scorecard 配置 |
| `COPY bundle/manifests ...` 等 | 标准 bundle 镜像目录布局 |

#### `bundle/tests/scorecard/config.yaml`

由 `config/scorecard/kustomization.yaml`、base 和 patches 合成。测试镜像版本来自现有 scorecard patch，目前是 `quay.io/operator-framework/scorecard-test:v1.42.3`。

### 2.4 Catalog/FBC：部分命令生成，channel 图人工维护

`catalog/` 不是 `make bundle` 的输出，也不会被 `make catalog-build` 自动更新。

| 文件 | 当前维护方式 | 生成输入 |
|---|---|---|
| `catalog/package.yaml` | 可由 `opm init` 初次生成；package/default channel 不变时无需每次重建 | package 名、默认 channel |
| `catalog/bundles.yaml` | 由 `opm render` 从已发布的 bundle 镜像生成 | v0.0.1、v0.0.2、v0.0.3 bundle 镜像 |
| `catalog/channel.yaml` | 当前工程中人工维护 | bundle CSV 名称及明确的 `replaces` 升级边 |
| `catalog.Dockerfile` | 可由 `opm generate dockerfile catalog` 初次生成；当前文件是 catalog build 的输入 | FBC 根目录和 opm base/builder image |

初次创建 package 文件时可执行：

```bash
bin/opm init memcached-operator \
  --default-channel=stable \
  --output yaml > catalog/package.yaml
```

本次升级 package 名和默认 channel 都不变，所以不需要重新执行 `opm init`。

`opm render` 会从 bundle 中读取 CSV、CRD、相关镜像等并编码为 `olm.bundle` FBC 对象；它不会替项目决定 stable channel 的升级顺序，因此 `catalog/channel.yaml` 仍要显式维护。

### 2.5 部署 YAML 是人工维护文件

以下文件不是 `make bundle` 或 `make catalog-build` 自动生成的：

- `deploy/olm/catalogsource.yaml`；
- `deploy/olm/operator.yaml`。

`CatalogSource.spec.image`、轮询周期、namespace、Subscription channel、批准策略和 `startingCSV` 都是部署策略，需人工维护。

`startingCSV` 只影响新建 Subscription 时选择的起始版本。已经安装 v0.0.2 后，**不要为了升级把 `startingCSV` 改成 v0.0.3**；升级应由 stable channel 新头版本和升级图驱动。

## 3. v0.0.3 发布前检查

所有命令均在工程根目录执行：

```bash
cd /root/.workspace/olm-demo/memcached-operator
```

定义本次使用的镜像名：

```bash
export RELEASE_VERSION=0.0.3
export PREVIOUS_VERSION=0.0.2
export IMAGE_REPO=docker.io/rune32bit/memcached-operator
export OPERATOR_IMG=${IMAGE_REPO}:v${RELEASE_VERSION}
export BUNDLE_IMG=${IMAGE_REPO}-bundle:v${RELEASE_VERSION}
export CATALOG_IMG=${IMAGE_REPO}-catalog:v${RELEASE_VERSION}
```

检查工具和集群：

```bash
go version
docker version
kubectl version --client
operator-sdk version
bin/opm version
kubectl config current-context
kubectl get crd clusterserviceversions.operators.coreos.com \
  subscriptions.operators.coreos.com \
  catalogsources.operators.coreos.com
```

期望结果：

- 所有命令退出码为 0；
- Operator SDK 为 v1.42.3，opm 为 v1.55.0，或团队已验证的兼容版本；
- `kubectl` 指向目标集群；
- 三个 OLM CRD 均存在。

检查当前升级起点：

```bash
kubectl get subscription memcached-operator -n memcached-demo \
  -o jsonpath='{.status.installedCSV}{"\n"}'

kubectl get csv memcached-operator.v0.0.2 -n memcached-demo \
  -o jsonpath='{.status.phase}{"\n"}'

kubectl get deployment memcached-operator-controller-manager \
  -n memcached-demo \
  -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
```

期望依次得到：

```text
memcached-operator.v0.0.2
Succeeded
docker.io/rune32bit/memcached-operator:v0.0.2
```

## 4. 一步步制作和发布 v0.0.3

### 步骤 1：修改版本输入和升级前驱

先确认旧值只出现一次：

```bash
grep -n '^VERSION ?= 0.0.2$' Makefile
grep -n '^  replaces: memcached-operator.v0.0.1$' \
  config/manifests/bases/memcached-operator.clusterserviceversion.yaml
```

然后修改：

```bash
sed -i 's/^VERSION ?= 0\.0\.2$/VERSION ?= 0.0.3/' Makefile

sed -i \
  's/^  replaces: memcached-operator\.v0\.0\.1$/  replaces: memcached-operator.v0.0.2/' \
  config/manifests/bases/memcached-operator.clusterserviceversion.yaml
```

检查：

```bash
grep -n '^VERSION ?= 0.0.3$' Makefile
grep -n '^  replaces: memcached-operator.v0.0.2$' \
  config/manifests/bases/memcached-operator.clusterserviceversion.yaml
```

期望两个 `grep` 都有且仅有一行输出。

基础 CSV 的 `metadata.name: memcached-operator.v0.0.0` 和 `spec.version: 0.0.0` 是生成占位值，可以保留；`operator-sdk generate bundle --version 0.0.3` 会覆盖它们。不要直接修改 `bundle/manifests/...clusterserviceversion.yaml`，因为下一次 `make bundle` 会覆盖该文件。

### 步骤 2：生成代码并运行测试

```bash
make manifests
make generate
make test
```

检查：

- 三条命令退出码都应为 0；
- `make test` 末尾不应有 `FAIL`；
- `config/crd/bases/cache.example.com_memcacheds.yaml` 的生成器版本和 schema 正常；
- `config/rbac/role.yaml` 包含控制器实际需要的 permissions。

可做额外静态检查：

```bash
go test ./...
go vet ./...
```

### 步骤 3：构建并推送 Operator 镜像

先登录镜像仓库：

```bash
docker login docker.io
```

构建：

```bash
make docker-build \
  VERSION=${RELEASE_VERSION} \
  IMG=${OPERATOR_IMG}
```

本地检查：

```bash
docker image inspect ${OPERATOR_IMG} \
  --format '{{.RepoTags}} {{.Id}}'
```

推送：

```bash
make docker-push \
  VERSION=${RELEASE_VERSION} \
  IMG=${OPERATOR_IMG}
```

远端检查：

```bash
docker buildx imagetools inspect ${OPERATOR_IMG}
```

期望结果：镜像可从仓库解析，并显示 manifest/digest；如果发布多架构镜像，还应检查目标架构是否都存在。

### 步骤 4：生成并校验 v0.0.3 bundle

```bash
make bundle \
  VERSION=${RELEASE_VERSION} \
  IMG=${OPERATOR_IMG}
```

`make bundle` 自带一次 `operator-sdk bundle validate ./bundle`。仍建议随后明确执行并保留日志：

```bash
operator-sdk bundle validate ./bundle
```

期望看到：

```text
All validation tests have completed successfully
```

逐项检查 CSV 的四个关键值：

```bash
grep -n 'name: memcached-operator.v0.0.3' \
  bundle/manifests/memcached-operator.clusterserviceversion.yaml

grep -n 'version: 0.0.3' \
  bundle/manifests/memcached-operator.clusterserviceversion.yaml

grep -n 'replaces: memcached-operator.v0.0.2' \
  bundle/manifests/memcached-operator.clusterserviceversion.yaml

grep -n 'image: docker.io/rune32bit/memcached-operator:v0.0.3' \
  bundle/manifests/memcached-operator.clusterserviceversion.yaml
```

四条命令都必须匹配。尤其不能出现：

```text
replaces: memcached-operator.v0.0.1
```

检查 channel 元数据：

```bash
grep -n 'operators.operatorframework.io.bundle.channels.v1: stable' \
  bundle/metadata/annotations.yaml

grep -n 'operators.operatorframework.io.bundle.channel.default.v1: stable' \
  bundle/metadata/annotations.yaml
```

检查 manager Kustomize 镜像已同步：

```bash
grep -nE 'newName: docker.io/rune32bit/memcached-operator|newTag: v0.0.3' \
  config/manager/kustomization.yaml
```

### 步骤 5：构建并推送 Bundle 镜像

```bash
make bundle-build \
  VERSION=${RELEASE_VERSION} \
  BUNDLE_IMG=${BUNDLE_IMG}

make bundle-push \
  VERSION=${RELEASE_VERSION} \
  BUNDLE_IMG=${BUNDLE_IMG}
```

检查本地和远端镜像：

```bash
docker image inspect ${BUNDLE_IMG} \
  --format '{{.RepoTags}} {{.Id}}'

docker buildx imagetools inspect ${BUNDLE_IMG}
```

还可以直接让 Operator SDK 从镜像校验，确认仓库中实际内容而不只是本地目录：

```bash
operator-sdk bundle validate ${BUNDLE_IMG}
```

期望所有校验通过，并且远端 bundle 镜像可拉取。

### 步骤 6：把 v0.0.3 加入 FBC

重新从三个已发布的 bundle 镜像渲染 `catalog/bundles.yaml`：

```bash
export BUNDLE_IMG_V001=${IMAGE_REPO}-bundle:v0.0.1
export BUNDLE_IMG_V002=${IMAGE_REPO}-bundle:v0.0.2
export FBC_BUNDLES_TMP=$(mktemp)

bin/opm render \
  ${BUNDLE_IMG_V001} \
  ${BUNDLE_IMG_V002} \
  ${BUNDLE_IMG} \
  --output yaml > ${FBC_BUNDLES_TMP}

mv ${FBC_BUNDLES_TMP} catalog/bundles.yaml
```

将 `catalog/channel.yaml` 明确更新为：

```bash
tee catalog/channel.yaml >/dev/null <<'EOF'
schema: olm.channel
package: memcached-operator
name: stable
entries:
  - name: memcached-operator.v0.0.1
  - name: memcached-operator.v0.0.2
    replaces: memcached-operator.v0.0.1
  - name: memcached-operator.v0.0.3
    replaces: memcached-operator.v0.0.2
EOF
```

这里形成的是一条连续升级链：

```text
v0.0.1 <-replaced-by- v0.0.2 <-replaced-by- v0.0.3
```

校验 FBC：

```bash
make catalog-validate
bin/opm validate catalog
```

期望两个命令退出码均为 0。

检查 FBC 中三个 bundle 和升级边：

```bash
grep -nE '^name: memcached-operator\.v0\.0\.[123]$' \
  catalog/bundles.yaml

grep -nE 'name: memcached-operator\.v0\.0\.[123]|replaces: memcached-operator\.v0\.0\.[12]' \
  catalog/channel.yaml
```

应能看到三个 bundle 名称，以及：

```text
v0.0.2 replaces v0.0.1
v0.0.3 replaces v0.0.2
```

### 步骤 7：构建并推送 Catalog 镜像

推荐为新 Catalog 使用不可变的新 tag：

```bash
make catalog-build CATALOG_IMG=${CATALOG_IMG}

docker run --rm ${CATALOG_IMG} validate /configs

make catalog-push CATALOG_IMG=${CATALOG_IMG}

docker buildx imagetools inspect ${CATALOG_IMG}
```

期望结果：

- `make catalog-build` 会先执行 `opm validate catalog`；
- 容器内 `/configs` 校验成功；
- 远端 `catalog:v0.0.3` 可解析到 digest。

## 5. 触发 OLM 升级到 v0.0.3

### 5.1 推荐方式：修改 CatalogSource 使用新的 Catalog tag

先记录升级前状态：

```bash
kubectl get catalogsource memcached-operator-catalog -n olm \
  -o jsonpath='{.spec.image}{"\n"}{.status.connectionState.lastObservedState}{"\n"}'

kubectl get subscription memcached-operator -n memcached-demo \
  -o jsonpath='{.status.currentCSV}{"\n"}{.status.installedCSV}{"\n"}{.status.state}{"\n"}'

kubectl get deployment memcached-operator-controller-manager \
  -n memcached-demo \
  -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'

export OLD_CATALOG_POD=$(kubectl get pods -n olm \
  -l olm.catalogSource=memcached-operator-catalog \
  -o jsonpath='{.items[0].metadata.name}')
```

触发 CatalogSource 重新加载：

```bash
kubectl patch catalogsource memcached-operator-catalog \
  -n olm \
  --type=merge \
  -p "{\"spec\":{\"image\":\"${CATALOG_IMG}\"}}"
```

也可以同步更新部署文件，保证下次重新 apply 不会回退：

```bash
sed -i \
  's#image: docker.io/rune32bit/memcached-operator-catalog:v0.0.1#image: docker.io/rune32bit/memcached-operator-catalog:v0.0.3#' \
  deploy/olm/catalogsource.yaml

kubectl apply -f deploy/olm/catalogsource.yaml
```

等待旧 Catalog Pod 退出和新 Pod Ready：

```bash
kubectl wait --for=delete pod/${OLD_CATALOG_POD} \
  -n olm --timeout=180s

kubectl wait --for=condition=Ready pod \
  -l olm.catalogSource=memcached-operator-catalog \
  -n olm --timeout=300s
```

检查 CatalogSource：

```bash
kubectl get catalogsource memcached-operator-catalog -n olm \
  -o jsonpath='{.spec.image}{"\n"}{.status.connectionState.lastObservedState}{"\n"}'

kubectl get pods -n olm \
  -l olm.catalogSource=memcached-operator-catalog \
  -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.containerStatuses[0].imageID}{"\n"}{end}'
```

期望：

- `spec.image` 为 `docker.io/rune32bit/memcached-operator-catalog:v0.0.3`；
- `lastObservedState` 为 `READY`；
- catalog Pod 的 imageID 是新 Catalog 的 digest。

确认 packageserver 已看到 stable 头版本：

```bash
kubectl get packagemanifest memcached-operator \
  -o jsonpath='{range .status.channels[?(@.name=="stable")]}{.name}{"\t"}{.currentCSV}{"\t"}{.currentCSVDesc.version}{"\n"}{end}'
```

期望：

```text
stable  memcached-operator.v0.0.3  0.0.3
```

### 5.2 等待 Subscription 自动生成和批准 InstallPlan

当前 Subscription 设置了：

```yaml
installPlanApproval: Automatic
```

因此不需要手工批准。观察 OLM 对象：

```bash
kubectl get subscription,installplan,csv -n memcached-demo -w
```

另一个终端中可以直接等待目标状态：

```bash
kubectl wait subscription/memcached-operator \
  -n memcached-demo \
  --for=jsonpath='{.status.installedCSV}'=memcached-operator.v0.0.3 \
  --timeout=600s

kubectl wait csv/memcached-operator.v0.0.3 \
  -n memcached-demo \
  --for=jsonpath='{.status.phase}'=Succeeded \
  --timeout=600s
```

如果某个环境把批准策略改为了 `Manual`，找到新 InstallPlan 后手工批准：

```bash
export NEW_INSTALLPLAN=$(kubectl get subscription memcached-operator \
  -n memcached-demo \
  -o jsonpath='{.status.installPlanRef.name}')

kubectl patch installplan ${NEW_INSTALLPLAN} \
  -n memcached-demo \
  --type=merge \
  -p '{"spec":{"approved":true}}'
```

当前工程的 Automatic 模式不执行这一步。

### 5.3 最终验收

检查 Subscription、InstallPlan 和 CSV：

```bash
kubectl get subscription memcached-operator -n memcached-demo \
  -o jsonpath='{.status.currentCSV}{"\n"}{.status.installedCSV}{"\n"}{.status.state}{"\n"}'

kubectl get installplan -n memcached-demo \
  --sort-by=.metadata.creationTimestamp

kubectl get csv -n memcached-demo
```

期望：

- `currentCSV` 和 `installedCSV` 都是 `memcached-operator.v0.0.3`；
- Subscription state 为 `AtLatestKnown`；
- 新 InstallPlan 为 `Complete`；
- v0.0.3 CSV phase 为 `Succeeded`；
- v0.0.2 CSV 在替换完成后被清理。

检查 Operator Deployment：

```bash
kubectl rollout status deployment/memcached-operator-controller-manager \
  -n memcached-demo --timeout=300s

kubectl get deployment memcached-operator-controller-manager \
  -n memcached-demo \
  -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'

kubectl get pods -n memcached-demo \
  -l control-plane=controller-manager
```

期望镜像为：

```text
docker.io/rune32bit/memcached-operator:v0.0.3
```

检查已有 Memcached operand 未受损：

```bash
kubectl get memcached memcached-sample -n memcached-demo -o yaml

kubectl rollout status deployment/memcached-sample \
  -n memcached-demo --timeout=300s

kubectl get deployment memcached-sample -n memcached-demo \
  -o jsonpath='{.spec.replicas}{"\t"}{.status.readyReplicas}{"\n"}'

kubectl get pods -n memcached-demo \
  -l app.kubernetes.io/instance=memcached-sample
```

如果示例 CR 仍是 `spec.size: 3`，则期望 desired/ready replicas 都为 3，并且 `status.nodes` 能持续更新。

最后检查 Operator 日志：

```bash
kubectl logs deployment/memcached-operator-controller-manager \
  -n memcached-demo \
  -c manager \
  --since=10m
```

不应出现持续的 RBAC forbidden、CRD 不兼容、镜像拉取或 reconcile 错误。

## 6. 保留固定 Catalog tag 时如何触发

当前 `deploy/olm/catalogsource.yaml` 使用固定 tag：

```text
docker.io/rune32bit/memcached-operator-catalog:v0.0.1
```

并设置：

```yaml
updateStrategy:
  registryPoll:
    interval: 30s
```

如果必须保持现有模式，可以把包含 v0.0.3 的 Catalog 再次推送到同一个 tag：

```bash
export MUTABLE_CATALOG_IMG=${IMAGE_REPO}-catalog:v0.0.1

make catalog-build CATALOG_IMG=${MUTABLE_CATALOG_IMG}
make catalog-push CATALOG_IMG=${MUTABLE_CATALOG_IMG}
docker buildx imagetools inspect ${MUTABLE_CATALOG_IMG}
```

然后等待 CatalogSource 的下一次轮询：

```bash
kubectl get catalogsource memcached-operator-catalog -n olm \
  -w -o custom-columns=NAME:.metadata.name,STATE:.status.connectionState.lastObservedState,LAST_POLL:.status.latestImageRegistryPoll
```

这种方式无需修改 Subscription；tag 对应的 digest 发生变化后，CatalogSource 会重建 catalog Pod并重新发布内容。

但可变 tag 容易受仓库缓存、代理缓存和错误覆盖影响。发布记录和问题回滚也更难审计，因此更推荐使用 `catalog:v0.0.3` 并显式更新 `CatalogSource.spec.image`。

## 7. 常见错误与定位

### 7.1 v0.0.3 仍然 replaces v0.0.1

原因：只修改或传入了 `VERSION=0.0.3`，没有更新基础 CSV 的 `spec.replaces`。

修复：

```bash
sed -i \
  's/^  replaces: memcached-operator\.v0\.0\.1$/  replaces: memcached-operator.v0.0.2/' \
  config/manifests/bases/memcached-operator.clusterserviceversion.yaml

make bundle VERSION=0.0.3 IMG=${OPERATOR_IMG}
```

### 7.2 Bundle 已推送但 OLM 不升级

原因：Bundle 不会被 CatalogSource 直接发现；Catalog 尚未包含 v0.0.3，或者 stable channel 头仍是 v0.0.2。

检查：

```bash
bin/opm validate catalog
cat catalog/channel.yaml
kubectl get packagemanifest memcached-operator -o yaml
```

### 7.3 PackageManifest 已是 v0.0.3，但 Subscription 不升级

检查：

```bash
kubectl describe subscription memcached-operator -n memcached-demo
kubectl get installplan -n memcached-demo -o yaml
kubectl get csv -n memcached-demo
```

重点查看：

- Subscription 是否订阅 `stable`；
- source/sourceNamespace 是否指向正确 CatalogSource；
- InstallPlan 是否等待人工批准；
- resolver 是否报告升级图断裂、依赖冲突或 Catalog 不健康；
- v0.0.3 CSV 的 `replaces` 是否准确指向 v0.0.2。

### 7.4 CatalogSource 一直不是 READY

```bash
kubectl describe catalogsource memcached-operator-catalog -n olm
kubectl get pods -n olm -l olm.catalogSource=memcached-operator-catalog
kubectl logs -n olm -l olm.catalogSource=memcached-operator-catalog --all-containers
```

重点检查 Catalog 镜像能否拉取、FBC 是否能启动、registry 网络是否正常，以及 `grpcPodConfig.securityContextConfig: restricted` 是否保留。

## 8. 发布前后的最小检查清单

发布前必须满足：

- [ ] `Makefile` 默认 `VERSION` 为 `0.0.3`，或每条命令显式传入 `VERSION=0.0.3`；
- [ ] 基础 CSV `spec.replaces` 为 `memcached-operator.v0.0.2`；
- [ ] 测试通过；
- [ ] Operator 镜像 v0.0.3 已推送并可解析；
- [ ] 生成 CSV 的 name/version/replaces/image 四项完全一致；
- [ ] bundle validation 通过；
- [ ] Bundle 镜像 v0.0.3 已推送并可校验；
- [ ] FBC 包含三个 bundle；
- [ ] stable channel 是连续的 `0.0.1 -> 0.0.2 -> 0.0.3`；
- [ ] `opm validate catalog` 通过；
- [ ] Catalog 镜像已推送并可解析。

升级完成必须满足：

- [ ] CatalogSource 为 READY 且使用新 Catalog digest；
- [ ] PackageManifest stable currentCSV 为 v0.0.3；
- [ ] Subscription installedCSV/currentCSV 为 v0.0.3；
- [ ] v0.0.3 InstallPlan 完成；
- [ ] v0.0.3 CSV 为 Succeeded；
- [ ] Operator Deployment 镜像为 v0.0.3；
- [ ] 原有 Memcached CR、Deployment 和 Pod 正常；
- [ ] Operator 日志无持续错误。
