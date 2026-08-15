# OpenTelemetry 学习与验证

本项目的 OpenTelemetry 集成用于观察 Memcached Controller 的真实
`Reconcile` 控制链路。它不会替换 controller-runtime 已有的 Prometheus
`/metrics` 端点，也不会把 Collector 安装逻辑交给 Memcached Operator。

## 数据流

```text
Memcached CR
  -> memcached.reconcile
     -> k8s.client.get       (Memcached)
     -> k8s.client.get       (Deployment)
     -> k8s.client.create    (Deployment)
  -> k8s.client.list         (Pod)
  -> k8s.client.subresource.update (status)
  -> console exporter -> Operator stdout
                       OR
  -> OTLP -> OpenTelemetry Collector -> Jaeger
```

`memcached.reconcile` 是一次调谐的根 Span。Kubernetes API 子 Span 由
`internal/telemetry` 中的 Client decorator 统一生成，Controller 业务分支
不需要重复编写 Start/End 样板。错误会记录为 Span Error（预期的
NotFound 不标记为错误）；创建 Deployment、扩容和 status 更新仍会在根
Span 上记录业务事件。

## 通过 Collector 和 Jaeger 查看链路

当前 `config/observability` overlay 已配置为 Trace 和 Metric 双 `otlp`
exporter，目标是 `observability` 命名空间中的 Collector：

```bash
kubectl apply -k config/observability
kubectl logs -n observability deploy/otel-collector -f
```

它默认使用本地镜像，使用 containerd 节点时可以这样构建并导入：

```bash
make docker-build IMG=example.com/memcached-operator:otel-otlp
docker save example.com/memcached-operator:otel-otlp | ctr -n k8s.io images import -
```

如果使用 Kind，请改用 `kind load docker-image`；其他集群则需要把镜像放到
节点可访问的 Registry。

创建 operand 并制造两次调谐：

```bash
kubectl apply -n memcached-demo -f config/samples/cache_v1alpha1_memcached.yaml
kubectl patch memcached memcached-sample -n memcached-demo \
  --type merge -p '{"spec":{"size":5}}'
```

日志中的每个 Span 会包含 `TraceID`、`SpanID`、父子关系、Attributes、Events
和 Resource；Metrics 会按周期打印 Instrument、DataPoints 和 Resource。

```bash
kubectl apply -f deploy/observability/jaeger.yaml
kubectl apply -f deploy/observability/otel-collector.yaml
```

完成 OTLP 链路后查看 Jaeger：

```bash
kubectl port-forward -n observability --address 0.0.0.0 \
  svc/jaeger-query 16686:16686
```

在 Windows 浏览器打开 `http://<CentOS_IP>:16686`，例如
`http://192.168.0.121:16686`，选择 `memcached-operator`，可以看到
Reconcile 根 Span 和各个 Kubernetes 操作子 Span。

## 环境变量

代码默认 Trace 和 Metric Exporter 都是 `none`，因此未部署 Collector 时
Operator 仍能正常运行；当前学习 overlay 将它们改为 `otlp`，发送到 Collector。

```text
OTEL_SERVICE_NAME=memcached-operator
OTEL_SERVICE_VERSION=0.0.4-otel
OTEL_TRACES_EXPORTER=otlp       # none | otlp | console
OTEL_METRICS_EXPORTER=otlp      # none | otlp | console
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability.svc.cluster.local:4317
OTEL_EXPORTER_OTLP_PROTOCOL=grpc
OTEL_EXPORTER_OTLP_INSECURE=true
```

当前项目为了保持学习路径简单，OTLP Exporter 固定使用 gRPC；因此不要把
`OTEL_EXPORTER_OTLP_PROTOCOL` 改成 `http/protobuf`。

如果本地不启动 Collector，可以将两个 exporter 改为 `console`，直接在
Operator 日志中学习 OTLP 之前生成的原始数据结构。

## 验证边界

```bash
make test
operator-sdk bundle validate ./bundle
make catalog-validate
```

Collector 不可用时，重点验证 Deployment 和 `status.nodes` 仍会正常收敛；
可观测性故障不能改变 Operator 的控制行为。
