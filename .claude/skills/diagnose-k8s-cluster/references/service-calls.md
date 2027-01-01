# Calls between services

Which service makes others slow or fail, and who is hurt by it. The source is `traces_service_graph_*`, one series per caller (`client`) and callee (`server`), written by OpenTelemetry eBPF Instrumentation (OBI), Beyla, the OpenTelemetry Collector `servicegraph` connector or Tempo.

A call shows that the caller **depends** on the callee. Trouble moves from callee to caller. The cause is the last service down the chain that is bad while everything it calls is good; those above it are its victims.

Extra placeholders:

| Written | With |
|---|---|
| `<E>` | `source, client_service_namespace, client, server_service_namespace, server` |
| `<SVC>`, `<NS>` | a service name as it stands in `client` or `server`, and its namespace. Equal names in two namespaces are two services |
| `<S>` | nothing, or a cluster matcher **with a leading comma**; `<K>` seldom fits these series |

`<S>` for OBI, where the empty alternative keeps databases and callers outside Kubernetes: `,client_k8s_cluster_name=~"prod|",server_k8s_cluster_name=~"prod|"`.

## What is there

```promql
count by (source, connection_type) (traces_service_graph_request_total)
```

- No series: calls are **unknown**. Say so. A service without a series is not measured; it is not idle.
- `source="obi"` or `"beyla"`: a call is counted on **both** sides. Never divide `…_failed_total` by `…_request_total`: that shows up to twice the errors. `…_request_total` itself shows twice the calls when caller and callee are on different nodes. The queries below allow for both.
- Collector and Tempo count a call once and always write both sides. For a side that was not measured (`virtual_node`, `database`) the time is 0 or a copy of the other side.
- No `traces_service_graph_request_client_seconds_count` although the total exists: the store may keep OTLP names. Drop `_seconds` from the names below; the values are still seconds. Missing too: call times are unknown, not fine.
- A `client` or `server` that is a node name or an address is a peer that the writer could not resolve, for example a call from the host.

## Sweep

**Failing calls**, as a share of all calls. OBI and Beyla first, then the others:

```promql
label_replace(topk(10, sum by (<E>) (rate(traces_service_graph_request_failed_total{source=~"obi|beyla"<S>}[<W>])) / ((sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{source=~"obi|beyla"<S>}[<W>])) or 0 * sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{source=~"obi|beyla"<S>}[<W>]))) + (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{source=~"obi|beyla"<S>}[<W>])) or 0 * sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{source=~"obi|beyla"<S>}[<W>])))) > 0.01), "check", "call_errors", "", "")
or label_replace(topk(10, sum by (<E>) (rate(traces_service_graph_request_failed_total{source!~"obi|beyla"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_total{source!~"obi|beyla"<S>}[<W>])) > 0) > 0.01), "check", "call_errors", "", "")
```

**Calls without an answer and server errors**, per calling workload, calls per second. OBI with HTTP only:

```promql
topk(10, sum by (k8s_cluster_name, k8s_namespace_name, k8s_owner_name, server_address, http_response_status_code) (rate(http_client_request_duration_seconds_count{http_response_status_code=~"0|5.."}[<W>])) > 0)
```

**Slow calls**: mean seconds as the caller sees them, or as the callee does where no caller is measured; then how many times that is of `<B>` ago. `calls_stopped` lists pairs that called each other at `<B>` and no longer do, with their old rate:

```promql
label_replace(topk(10, (sum by (<E>) (rate(traces_service_graph_request_client_seconds_sum{client!="user"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client!="user"<S>}[<W>])) > 0.1) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_sum{server!=""<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server!=""<S>}[<W>])) > 0.1))), "check", "call_seconds", "", "")
or label_replace(topk(10, (sum by (<E>) (rate(traces_service_graph_request_client_seconds_sum{client!="user"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client!="user"<S>}[<W>])) > 0.1) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_sum{server!=""<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server!=""<S>}[<W>])) > 0.1)) / (sum by (<E>) (rate(traces_service_graph_request_client_seconds_sum{client!="user"<S>}[<W>] offset <B>)) / (sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client!="user"<S>}[<W>] offset <B>)) > 0.1) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_sum{server!=""<S>}[<W>] offset <B>)) / (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server!=""<S>}[<W>] offset <B>)) > 0.1))), "check", "call_times_before", "", "")
or label_replace(topk(10, sum by (<E>) (rate(traces_service_graph_request_total{client!=""<S>}[<W>] offset <B>)) > 0.1 unless sum by (<E>) (rate(traces_service_graph_request_total{client!=""<S>}[<W>])) > 0), "check", "calls_stopped", "", "")
```

More than about 1% errors, or more than 2 times slower and at least 5 ms, is worth a look. One incident fills a row per hop, so ten rows are soon full: then add a namespace to the matchers and ask again. Errors that were there at `<B>` too are a separate, older problem: report them, but not as the cause of the new one.

## Find the cause

Start at the service the user names, or at the worst row. Fetch everything around it, now and at T minus `<B>`:

```promql
label_replace((sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|"<S>}[<W>])) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|"<S>}[<W>]))), "value", "calls_out_per_s", "", "")
or label_replace((sum by (<E>) (rate(traces_service_graph_request_client_seconds_sum{client="<SVC>",client_service_namespace=~"<NS>|",client!="user"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|",client!="user"<S>}[<W>])) > 0) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_sum{client="<SVC>",client_service_namespace=~"<NS>|"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|"<S>}[<W>])) > 0)), "value", "calls_out_seconds", "", "")
or label_replace((sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|"<S>}[<W>])) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|"<S>}[<W>]))), "value", "calls_in_per_s", "", "")
or label_replace((sum by (<E>) (rate(traces_service_graph_request_client_seconds_sum{server="<SVC>",server_service_namespace=~"<NS>|",client!="user"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|",client!="user"<S>}[<W>])) > 0) or sum by (<E>) (rate(traces_service_graph_request_server_seconds_sum{server="<SVC>",server_service_namespace=~"<NS>|"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|"<S>}[<W>])) > 0)), "value", "calls_in_seconds", "", "")
```

The share of them that fails; no row means none:

```promql
label_replace(sum by (<E>) (rate(traces_service_graph_request_failed_total{client="<SVC>",client_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])) / (((sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])) or 0 * sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>]))) + (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])) or 0 * sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{client="<SVC>",client_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])))) > 0), "value", "calls_out_errors", "", "")
or label_replace(sum by (<E>) (rate(traces_service_graph_request_failed_total{client="<SVC>",client_service_namespace=~"<NS>|",source!~"obi|beyla"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_total{client="<SVC>",client_service_namespace=~"<NS>|",source!~"obi|beyla"<S>}[<W>])) > 0), "value", "calls_out_errors", "", "")
or label_replace(sum by (<E>) (rate(traces_service_graph_request_failed_total{server="<SVC>",server_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])) / (((sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])) or 0 * sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>]))) + (sum by (<E>) (rate(traces_service_graph_request_server_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])) or 0 * sum by (<E>) (rate(traces_service_graph_request_client_seconds_count{server="<SVC>",server_service_namespace=~"<NS>|",source=~"obi|beyla"<S>}[<W>])))) > 0), "value", "calls_in_errors", "", "")
or label_replace(sum by (<E>) (rate(traces_service_graph_request_failed_total{server="<SVC>",server_service_namespace=~"<NS>|",source!~"obi|beyla"<S>}[<W>])) / (sum by (<E>) (rate(traces_service_graph_request_total{server="<SVC>",server_service_namespace=~"<NS>|",source!~"obi|beyla"<S>}[<W>])) > 0), "value", "calls_in_errors", "", "")
```

Then follow the calls **down**, one service at a time:

| Calls out of it | Then |
|---|---|
| one got slower or fails | go to that callee and ask again |
| a callee has no row any more, or its rate fell to zero, while the calls into this service fail | that callee is down or unreachable: see below |
| none changed, calls into it are slower or fail | this service is the **cause**. Go to "From service to resource" |
| none changed, but it receives or sends many times more calls | the load is the cause. Go **up**: who sends more? |

- **Follow the change, not the longest time.** Do not subtract the time of the calls out from the time of the calls in and blame the rest on the service. A caller that waits for a free connection to a slow callee shows that wait as its own time. If a call out got many times slower, go there, however short it looks.
- **Errors and timeouts travel up.** Status `0` means that OBI saw no readable answer: mostly the callee is down, or the caller gave up first. Every service above a dead one can show it, and the living ones in between answer 502 for it. Take the **lowest** pair, and check whether that callee still answers anything (`http_server_request_duration_seconds_count`).
- **A call that never got a connection** can be missing from `traces_service_graph_*` of OBI: no error, only a rate that drops. A call that timed out after connecting is there, with the timeout as its time, but for callers not written in Go it does not count as failed: look for status `0` and the longer time.
- **A callee that nobody measures from the inside** (a managed database, an external API) can be named, not explained.
- **A queue or topic**: a slow consumer does not slow the sender. For OBI the callee of such a call is the broker, and a slow broker does.
- **The callee's own count can be too low** when it is starved. A gap between the two sides is a measuring loss, not less traffic.

**A callee that is down.** Replicas wanted, replicas available, and ready addresses behind its Service. Ask now and at T minus `<B>`:

```promql
label_replace(max by (namespace, deployment) (kube_deployment_spec_replicas{namespace="<NS>",deployment="<SVC>",<K>}), "value", "replicas_wanted", "", "")
or label_replace(max by (namespace, deployment) (kube_deployment_status_replicas_available{namespace="<NS>",deployment="<SVC>",<K>}), "value", "replicas_available", "", "")
or label_replace(max by (namespace, statefulset) (kube_statefulset_replicas{namespace="<NS>",statefulset="<SVC>",<K>}), "value", "replicas_wanted", "", "")
or label_replace(max by (namespace, statefulset) (kube_statefulset_status_replicas_ready{namespace="<NS>",statefulset="<SVC>",<K>}), "value", "replicas_available", "", "")
or label_replace(count by (namespace, endpoint) (group by (namespace, endpoint, ip) (kube_endpoint_address{namespace="<NS>",endpoint="<SVC>",ready="true",<K>})), "value", "addresses", "", "")
```

No `addresses` at T minus `<B>` either: unknown, newer kube-state-metrics do not export it by default. Wanted 0: somebody or something scaled it down. Wanted but not available: [node-health.md](node-health.md) or [cpu-memory.md](cpu-memory.md). No ready replica is a resource finding of its own; the chain above it can be *proven* with it.

**Who is hurt?** From the cause, follow the calls up in the same way: every caller whose calls got slower or fail in the same minutes. Name the callers that did not change as well; they have a timeout, a cache or a fallback.

## From service to resource

The name in the series is a service, not a pod. OBI knows its pods. For a service that is gone, ask at T minus `<B>`:

```promql
group by (k8s_cluster_name, service_namespace, service_name, k8s_namespace_name, k8s_pod_name, k8s_node_name) (target_info{service_name="<SVC>",service_namespace="<NS>"})
```

Series with `client_k8s_pod_uid` and `server_k8s_pod_uid`: match the value with `uid` of `kube_pod_info`. Otherwise look for a workload with that name in `kube_pod_info{created_by_name=~"<SVC>.*"}`, and say that the match is by name.

For these pods run "From a named slow pod" and "What was changed" of step 5, then the file for the resource where it waits. The chain is *proven* only with all of: the callee changed first or in the same minutes, the calls in between changed, and the callee itself has the three findings, its own limit, or no ready replica.

**No resource is short?** Then report "the trouble starts in `<SVC>`, reason not visible in metrics", with these leads:

- Its CPU use per call did not grow, but each call takes longer: it **waits** in the application (a lock, a full pool, a dependency that is not measured), it does not compute.
- A caller or a route that is new since `<B>`. Take the plain counter: a single call, to an admin page for example, has no rate any more.

  ```promql
  group by (k8s_pod_name, http_route) (http_server_request_duration_seconds_count{k8s_namespace_name="<NS>",k8s_owner_name="<SVC>"}) unless group by (k8s_pod_name, http_route) (http_server_request_duration_seconds_count{k8s_namespace_name="<NS>",k8s_owner_name="<SVC>"} offset <B>)
  ```
- Peers of `obi_network_flow_bytes_total` with this workload as `k8s_src_owner_name` that the calls do not show: dependencies nobody traces.

## More from OBI

Each group is a feature that must be switched on, so expect only some:

| Series | Use |
|---|---|
| `http_client_request_duration_seconds_*`, `rpc_client_call_duration_seconds_*` | per calling **pod** (`k8s_pod_name`), callee as `server_address`, status in `http_response_status_code` or `rpc_response_status_code`. Counted once: the better source for an error share, and it shows one bad replica |
| `http_server_request_duration_seconds_*`, `rpc_server_call_duration_seconds_*` | per serving pod, route and status |
| `db_client_operation_duration_seconds_*`, `db_server_…` | per operation and table (`db_operation_name`, `db_collection_name`): which statement got slow |
| `obi_stat_tcp_retransmits_total`, `obi_stat_tcp_rtt_seconds_*`, `obi_stat_tcp_failed_connections_total` | network between two workloads (`k8s_src_owner_name`, `k8s_dst_owner_name`). Retransmits to a callee that is down or starved are an effect: check its pods first, then [disk-network.md](disk-network.md). In `failed_connections`, `src` can be the serving side |
| `obi_network_flow_bytes_total` | bytes between two workloads: who fills a NIC, and with whom it talks |

- Scraped without `honor_labels`, `job` and `instance` of OBI become `exported_job` and `exported_instance`; the `k8s_*` labels stay.
- A 4xx answer is an error for the caller only. Where both sides report the call, `call_errors` shows half of that share.
- Percentiles: `histogram_quantile(0.9, sum by (le, <E>) (rate(traces_service_graph_request_server_seconds_bucket{…}[<W>])))`. The largest default bucket of OBI is 10 s, so longer calls read as 10.
