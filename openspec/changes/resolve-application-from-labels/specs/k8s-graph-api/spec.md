# Spec Delta

## MODIFIED Requirements

### Requirement: The controller second stage is read ahead of the first

The Deployment and CronJob label and annotation families SHALL be issued with the first stage, restricted to the direct Deployment / CronJob owner names plus each first-stage ReplicaSet / Job name without its final `-` segment. Once the first stage returns, every name it resolves that the early read did not cover SHALL be read. A row of the early read on no loaded pod's owner chain SHALL leave the body unchanged.

#### Scenario: A Deployment is read with its ReplicaSet

- **WHEN** a loaded pod is owned by ReplicaSet `orders-7c9f8d`, which Deployment `orders` owns
- **THEN** `kube_replicaset_owner` restricted to `replicaset="orders-7c9f8d"` , and `kube_deployment_labels` and `kube_deployment_annotations` restricted to `deployment="orders"`, are issued in the same round, and no further query of either Deployment family is issued

#### Scenario: A CronJob is read with its Job

- **WHEN** a loaded pod is owned by Job `nightly-29318400`, which CronJob `nightly` controls
- **THEN** `kube_job_owner` restricted to `job_name="nightly-29318400"` , and `kube_cronjob_labels` and `kube_cronjob_annotations` restricted to `cronjob="nightly"`, are issued in the same round

#### Scenario: A name outside the convention is read afterwards

- **WHEN** a loaded pod is owned by Job `manual-run`, created by hand from CronJob `nightly` and carrying no tracking-id of its own
- **THEN** the early read names `cronjob="manual"`, `kube_cronjob_labels` and `kube_cronjob_annotations` are read for `nightly` once `kube_job_owner` returns, and the pod's `data.application` is `nightly`'s Application

#### Scenario: A wrong early name leaves the body unchanged

- **WHEN** a loaded pod is owned by ReplicaSet `api-5d4f` that no Deployment owns, and a Deployment `api` carrying a tracking-id exists in the same namespace
- **THEN** the early read may return `api`'s label or annotation row, the pod's `data.owner` stays `{kind: "ReplicaSet", name: "api-5d4f"}`, and the body is byte-identical to the body an unrestricted read produces
