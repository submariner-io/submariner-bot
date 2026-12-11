# submariner-bot

## How it works

submariner-bot listens for webhook events on port 3000 over http. Those events
are in the github webhook event format
described in the [GitHub webhook events documentation](https://docs.github.com/en/developers/webhooks-and-events/webhooks/webhook-events-and-payloads)

We use a [library](https://github.com/go-playground/webhooks/tree/master/github) that provides a good interface to handle those events
which are handled in the [handler.go file](https://github.com/submariner-io/submariner-bot/blob/devel/pkg/handler/handler.go):

## Per-repository config

Each repository can ship a `.submarinerbot.yaml` on the PR base branch. Example used by
[submariner-io/releases](https://github.com/submariner-io/releases):

```yaml
auto-approve:
  only-paths:
    - releases/v*.yaml
```

When a PR is opened or updated and **every** changed file matches `only-paths`, the bot
approves the PR (any base branch). Renames must match on both the new and previous
paths. The PR must come from a branch in the same repository, and its author must have
write access to it. The configuration is read from the base branch. The bot does not
enable auto-merge, and its approval counts as one approval: the branch protection rules
still decide what else is needed to merge. When a push leaves the PR no longer matching,
or its author or files cannot be checked, the bot withdraws its earlier approval.

`only-paths` patterns ending in `/*` or `/` match that directory prefix; other patterns
use Go `path.Match` (e.g. `releases/v*.yaml`).

## Developing and testing locally

You need Go to run and test submariner-bot locally:

```bash
export GO111MODULE=on
export GITHUB_TOKEN=<a token, you can create one in https://github.com/settings/tokens>
export WEBHOOK_SECRET=your-random-phrase # this is a password for anybody accessing submariner-bot
export SSH_PK=/your/ssh/private/key
go run pkg/main/main.go  # or just do it from your favorite IDE
```

Then you can push events to localhost:3000.
There are probably tools to simulate events but if you want to simulate it on your host you can create a public endpoint with
[ngrok](https://ngrok.com/).
You should sign up for the free version so your tunnels will not be time-limited.

On another terminal (keep it open):

```bash
$ ngrok authtoken <this is provided when you sign-up, optional>
$ ngrok http  3000
ngrok by @inconshreveable                                                    (Ctrl+C to quit)

Session Status                online
Account                       your-email (Plan: Free)
Version                       2.3.40
Region                        United States (us)
Web Interface                 http://127.0.0.1:4040
Forwarding                    http://f05c3eb7fe60.ngrok.io -> http://localhost:3000
Forwarding                    https://f05c3eb7fe60.ngrok.io -> http://localhost:3000

Connections                   ttl     opn     rt1     rt5     p50     p90
                              0       0       0.00    0.00    0.00    0.00
```

At this point you'll need a submariner admin to [setup your webhook](https://github.com/organizations/submariner-io/settings/hooks/new)
while in development with the forwarding address `https://f05c3eb7fe60.ngrok.io` and your WEBHOOK_SECRET.

Try not to close ngrok to avoid the webhook URL from changing (starting a new session)

## setup

```bash
export NS=pr-brancher-webhook
kubectl create namespace $NS
# create a bot account with permission to your repos, and create a token in your bot account: https://github.com/settings/tokens
kubectl create -n $NS secret generic pr-brancher-secrets --from-file=ssh_pk=./id_rsa --from-literal=githubToken=$GITHUB_TOKEN
kubectl apply -n $NS -f deployment/role.yml
kubectl apply -n $NS -f deployment/deployment.yaml
kubectl apply -n $NS -f deployment/service.yml

```

### setup with https/letsencrypt

```bash
kubectl apply --validate=false -f https://github.com/jetstack/cert-manager/releases/download/v0.12.0/cert-manager.yaml
kubectl apply -f deployment/letsencrypt-prod-issuer.yaml # you may need to edit the class in the yaml based on your ingress
```

## Deployment

The submariner-bot is deployed on an OpenShift cluster using BuildConfig for automated builds from GitHub.

### Triggering a Rebuild

Builds are automatically triggered via GitHub webhook when changes are pushed to the repository.

To manually trigger a rebuild (requires appropriate permissions):

```bash
oc start-build submariner-bot-git -n submariner-bot --follow
```

### Updating the Deployment

After a new image is built, the deployment will automatically pick up the new image due to `imagePullPolicy: Always`.
