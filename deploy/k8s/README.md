# TicketRush on Kubernetes

```bash
deploy/k8s/up.sh           # create or update everything (first time: about 3 minutes)
deploy/k8s/up.sh --build   # the same, after changing code
deploy/k8s/smoke.sh        # buy a ticket and check the email arrives (needs jq)
deploy/k8s/down.sh         # delete the cluster and its data
```

Needs `docker`, `k3d` and `kubectl`. App: http://localhost:8088. Emails: http://mailpit.localhost:8088.

**Local only:** payments are fake and the passwords are throwaway ones kept in git. The payment service isn't deployed, because it needs Stripe keys; its database is there for later.

## Layout

| Folder | What |
|---|---|
| `base/` | Our services, the same in every environment |
| `data/` | Postgres (CloudNativePG), Redpanda, Redis, Mailpit |
| `migrations/`, `seed/` | Jobs that create the tables and the demo event |
| `overlays/local/` | What is specific to this machine, in the order `up.sh` applies it: `config`, `data`, `migrations`, `seed`, `apps` |

`base/` expects three things from the environment: ConfigMap `platform`, Secret `databases` and Secret `user-signing-key`. Another environment gets its own overlay and provides its own.

Migrations are read from `services/<svc>/db`. **Add each new migration file to the `kustomization.yaml` there**, or it won't run.

## Who may talk to whom

`overlays/local/apps/network-policy.yaml` blocks all incoming traffic, then opens single doors. To use a data store, a pod needs the matching label: `uses-postgres`, `uses-redis`, `uses-kafka` or `uses-smtp`.

## Good to know

- **Pods often show 1 or 2 restarts right after starting.** A new pod's network access arrives a moment after the pod, so its first database connection is refused and it starts again. Readiness keeps traffic away until it works.
- **booking runs 1 pod**, because fake payments live in its memory. Restarting it forgets the unpaid ones.
- **Everyone shares one login limit** (10 a minute), because k3d hides the real client address.

## Look around

```bash
kubectl config set-context k3d-ticketrush --namespace ticketrush
kubectl get pods
kubectl logs -l app=booking --tail=20
kubectl get hpa,pdb,networkpolicy
kubectl get cluster postgres                                  # which pod is the primary
kubectl exec -it postgres-1 -c postgres -- psql -d booking    # any database name
```
