# Calls between workloads

Contents: [check the series](#check-the-series) · [calls of a pod](#calls-of-a-pod) · [rate, errors, latency](#rate-errors-latency) · [namespace overview](#namespace-overview) · [pods behind a Service](#pods-behind-a-service) · [callers of a Service](#callers-of-a-service) · [unknown peers](#unknown-peers) · [where to stop](#where-to-stop)

`traces_service_graph_request_total` has one series per caller and callee: `client` → `server`, with `client_k8s_pod_uid` → `server_k8s_pod_uid`. `client` and `server` are service names chosen by the instrumentation. **Pod names come only from the UIDs**, through `kube_pod_info`.

- Never filter these series by cluster, namespace, az or env. Get pod UIDs first and match on them, at most 100 per query.
- Look a peer's UID up **without** `<K>`: it can be in another cluster, and that lookup is the only thing that tells.
- Fixed matchers: `client!~"user|unknown",server!~"user"`. Keep `server="unknown"`; see [unknown peers](#unknown-peers).
- `edge_relation="link"` marks an asynchronous dependency through a queue or broker. Include it when asking who depends on whom; exclude it (`edge_relation!="link"`) from rates, errors and latency.
- Only traced traffic exists here. No row means "no traced call was measured", never "no call". For rare calls or failures also look at `last_over_time(…)`: a series that exists while its rate is 0 had at least one call.

## Check the series

```promql
count by (__name__) (last_over_time({__name__=~"traces_service_graph_request_(total|failed_total|server_seconds_bucket)"}[<W>]))
```

No `_total`: there is no call data. No `_failed_total`: error ratios are unknown, not 0.

## Calls of a pod

1. Pod UIDs:

   ```promql
   group by (<C>, namespace, pod, uid) (last_over_time(kube_pod_info{<K>,namespace="<NS>",pod=~"<POD>",uid!=""}[<W>]))
   ```

2. Outbound, requests per second. A label can hold a connection string with a password; the `label_replace` pair removes user info and parameters, so keep it in every query that returns `client` or `server`:

   ```promql
   sum by (client, server, client_k8s_pod_uid, server_k8s_pod_uid, edge_relation, client_server_address, client_network_peer_address, client_net_peer_name) (label_replace(label_replace(rate(traces_service_graph_request_total{client!~"user|unknown",server!~"user",client_k8s_pod_uid=~"<UID>"}[<W>]), "client", "$1$3", "client", "(.*?://)([^/?#]*@)?([^?;]*).*"), "server", "$1$3", "server", "(.*?://)([^/?#]*@)?([^?;]*).*")) > 0
   ```

3. Inbound:

   ```promql
   sum by (client, server, client_k8s_pod_uid, server_k8s_pod_uid, edge_relation) (label_replace(label_replace(rate(traces_service_graph_request_total{client!~"unknown",server!~"user",server_k8s_pod_uid=~"<UID>"}[<W>]), "client", "$1$3", "client", "(.*?://)([^/?#]*@)?([^?;]*).*"), "server", "$1$3", "server", "(.*?://)([^/?#]*@)?([^?;]*).*")) > 0
   ```

   `client="user"` is a caller without instrumentation: report "untraced callers", identity unknown. Rows where both UIDs are equal and `server` contains `://` are the pod's own **outbound** calls: leave them out. Callers whose call has no server UID, by Service name or by IP, are missing; add [callers of a Service](#callers-of-a-service).

4. Names of the peers, in any cluster:

   ```promql
   group by (<C>, namespace, pod, uid) (last_over_time(kube_pod_info{uid=~"<UIDS>"}[<W>]))
   ```

Read the other side of each row, first match wins:

| Row | Peer is |
|---|---|
| both UIDs equal, and one label contains `://` | the UID on the `://` side is a copy of the other: use the label, as below |
| UID set | that pod. If `kube_pod_info` does not know it: with `server="unknown"` use the peer address, otherwise give the UID |
| UID empty, label contains `://` | the host in the label: `<svc>.<ns>` or `<pod>.<svc>.<ns>` is a Service **in the caller's own cluster**; if `kube_service_info` has none there, it is external |
| `server="unknown"` | see [unknown peers](#unknown-peers) |
| UID empty, plain label | external; only the name is known |

## Rate, errors, latency

For a pair of pods. Other cases:

- **Peer without UID, or with a copied UID**: match the label too. Step 2 shows it without credentials, the stored value has them, so match `server=~"<scheme>://([^/?#]*@)?<host and rest, escaped>([?;].*)?"`. For `server="unknown"` also match the peer-address label; otherwise different peers are added together.
- **All inbound calls of a pod**: use `client!~"unknown"` in both halves, so that untraced callers count, and list `client_k8s_pod_uid, server` in `by` (with the `label_replace` pair). Drop the rows with equal UIDs and `://`, then add up.

Run the denominator alone first. If it has no row, the matcher is wrong or nothing was measured, and the ratio is **unknown**.

Failed share of requests, 0 to 1. Always give the request rate (the denominator) with it:

```promql
sum by (client_k8s_pod_uid, server_k8s_pod_uid) (rate(traces_service_graph_request_failed_total{client!~"user|unknown",server!~"user",edge_relation!="link",client_k8s_pod_uid=~"<UID>",server_k8s_pod_uid=~"<UIDS>"}[<W>])) / sum by (client_k8s_pod_uid, server_k8s_pod_uid) (rate(traces_service_graph_request_total{client!~"user|unknown",server!~"user",edge_relation!="link",client_k8s_pod_uid=~"<UID>",server_k8s_pod_uid=~"<UIDS>"}[<W>]))
```

A denominator row without a ratio row, while `_failed_total` exists elsewhere in the window: no failures were measured on this edge.

p90 in **milliseconds**, as the server saw it, without network time. A result equal to the largest finite bucket means "at least this":

```promql
1000 * histogram_quantile(0.90, sum by (client_k8s_pod_uid, server_k8s_pod_uid, le) (rate(traces_service_graph_request_server_seconds_bucket{client!~"user|unknown",server!~"user",edge_relation!="link",client_k8s_pod_uid=~"<UID>",server_k8s_pod_uid=~"<UIDS>"}[<W>])))
```

For a pod that existed in only part of the window, a rate can be the mean over the whole window or over the pod's own time, depending on the window's length. To compare such pods, shorten the window to the time both ran, or use `increase` and give the number of requests.

Several series can describe one edge: add rates and buckets first, then divide or take the quantile. Never average ratios or quantiles.

## Namespace overview

Busiest outbound calls of a namespace. This reads every trace series; for a small namespace match the UIDs instead:

```promql
topk(30, sum by (client_pod, server, server_k8s_pod_uid, client_server_address, client_network_peer_address, client_net_peer_name) (label_replace(label_replace(rate(traces_service_graph_request_total{client!~"user|unknown",server!~"user",edge_relation!="link",client_k8s_pod_uid!=""}[<W>]), "client", "$1$3", "client", "(.*?://)([^/?#]*@)?([^?;]*).*"), "server", "$1$3", "server", "(.*?://)([^/?#]*@)?([^?;]*).*") * on (client_k8s_pod_uid) group_left (client_pod) group by (client_k8s_pod_uid, client_pod) (label_copy(last_over_time(kube_pod_info{<K>,namespace="<NS>",uid!=""}[<W>]), "uid", "client_k8s_pod_uid", "pod", "client_pod"))))
```

## Pods behind a Service

`targetref_name` is the pod's name:

```promql
group by (<C>, namespace, label_kubernetes_io_service_name, targetref_name) (group by (<C>, namespace, endpointslice, targetref_name) (last_over_time(kube_endpointslice_endpoints{<K>,namespace="<NS>",targetref_kind=~"Pod|",targetref_name!=""}[<W>])) * on (<C>, namespace, endpointslice) group_left (label_kubernetes_io_service_name) group by (<C>, namespace, endpointslice, label_kubernetes_io_service_name) (last_over_time(kube_endpointslice_labels{<K>,namespace="<NS>",label_kubernetes_io_service_name="<SERVICE>"}[<W>])))
```

These were endpoints at some time in the window, ready or not, in this cluster only: in a multi-cluster mesh, sibling clusters can back the same Service. Empty although the Service exists: check `count(last_over_time(kube_endpointslice_labels{label_kubernetes_io_service_name!=""}[<W>]))`. If that is empty too, kube-state-metrics lacks the endpointslice label allowlist and the pods are unknown.

The Service itself, with `cluster_ip` (`None` = headless):

```promql
group by (<C>, namespace, service, cluster_ip) (last_over_time(kube_service_info{<K>,namespace="<NS>",service="<SERVICE>"}[<W>]))
```

## Callers of a Service

Add up three sources. Other address forms are missed, so call the list a lower bound. Name the callers with step 4 above.

1. Calls with a traced server: [inbound calls](#calls-of-a-pod) of the backing pods. A pod behind two Services cannot be split.
2. Calls known only by a connection string. Keep rows whose `server_k8s_pod_uid` is empty or equals the client's:

   ```promql
   sum by (client_k8s_pod_uid, client, server_k8s_pod_uid, server) (label_replace(label_replace(rate(traces_service_graph_request_total{client!~"user|unknown",server=~"(jdbc:)?[^:/]+://([^/?#]*@)?(([^./:@]+[.])?<SERVICE>[.]<NS>([.]svc[^/:?#;]*)?|<SERVICE>)(:[0-9]+)?([/?#;].*)?"}[<W>]), "client", "$1$3", "client", "(.*?://)([^/?#]*@)?([^?;]*).*"), "server", "$1$3", "server", "(.*?://)([^/?#]*@)?([^?;]*).*")) > 0
   ```

3. Calls whose server was not traced. `<ADDR>` is one regex for every address the Service can have:

   `(([^.:]+[.])?<SERVICE>[.]<NS>([.]svc[^:[]*)?|<SERVICE>|<IP>)(:[0-9]+)?([[].*)?`

   `<IP>` is the `cluster_ip` (not `None`) and the `pod_ip` of each backing pod, joined with `|`, with dots as `[.]`. Pod IPs cover headless Services and client-side load balancing.

   ```promql
   sum by (client_k8s_pod_uid, client_server_address, client_network_peer_address, client_net_peer_name) (rate(traces_service_graph_request_total{server="unknown",client!~"user|unknown",client_server_address=~"<ADDR>" or server="unknown",client!~"user|unknown",client_server_address="",client_network_peer_address=~"<ADDR>" or server="unknown",client!~"user|unknown",client_server_address="",client_network_peer_address="",client_net_peer_name=~"<ADDR>"}[<W>])) > 0
   ```

For 2 and 3 keep only callers in the Service's **own cluster**: the same name or IP elsewhere is another Service. A bare `<SERVICE>` without namespace counts only for callers in the Service's namespace.

## Unknown peers

`server="unknown"`: the callee had no instrumentation. Take the **first non-empty** of `client_server_address`, `client_network_peer_address`, `client_net_peer_name`; do not fall back to a later one. Remove a trailing `[…]` and `:port`. Then, in the caller's cluster:

1. `<svc>.<ns>`, `<svc>.<ns>.svc…` or `<pod>.<svc>.<ns>…`: `kube_service_info` with that name and namespace.
2. A name without a dot: a Service in the caller's own namespace.
3. An IP: `kube_service_info{<K>,cluster_ip="<IP>"}`, and if empty `kube_pod_info{<K>,pod_ip="<IP>"}`, both wrapped in `last_over_time`. Still empty: repeat the pod lookup without `<K>`; one holder is a candidate in another cluster, several are ambiguous. Several pods on one address: with `host_network="true"` say "a pod on node X"; otherwise the address was reused, so compare the last-seen times.
4. Otherwise "external: <address>". `api.example.com` also looks like Service `example` in namespace `com`; the empty lookup shows that it is external.

A row with all three labels empty cannot be identified.

## Where to stop

- A public host name behind an Istio gateway: the routes are not in VictoriaMetrics. Report "external: <host>".
- An IP that exists in several clusters: ambiguous.
- Longer chains: go one hop at a time from named pods and say how many hops you followed. A chain of edges does not prove that one request took that path.
