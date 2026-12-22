# Multi-step app scenarios

`apteva test --tier 3 ./` uses the Server simulation runtime. Existing app YAML works directly. Each attempt pins the test project revision and sends a scoped driver scenario to Server. Use matching CLI and Server builds with owner access. An incompatible Server fails the test before the agents start.

With `--json`, each attempt includes `simulation_id`, `revision` and `simulation_score`. A temporary project and its reports are removed during teardown by default. Keep the JSON in CI. With an explicit existing test project the simulation remains in its history.

The CLI owns the local app build, binaries, files, installed skills, test agents, driver and peer servers. Run trusted tests in an isolated project because they can execute code and contact configured providers. Server receives named outcomes and measurements. Fixture file contents, shell commands and HTTP bodies stay out of the evidence request.

For client workflows requiring several HTTP
or SSE interactions, a scenario can provide `setup.driver`:

```yaml
name: chat-attachment
setup:
  app:
    path: .
    spawnable: true
    config:
      attachment_storage: "true"
    bindings:
      storage: app
  apps:
    - path: ../tickets
      spawnable: true
      bindings:
        storage: app
  agents: 1
  driver: [go, -C, .., test, -tags=scenario, -run, '^TestScenario_ImageStorageTicket$', -count=1, .]
directive: Answer requests in the originating conversation.
timeout: 9m
trajectory_assert:
  - tool_called: tickets_add_attachment
```

App paths retain the existing runner convention (relative to the invoking working
directory). The driver runs in the YAML file's directory. `setup.apps` installs
additional test peers without changing the app's production dependencies. Peers
can specify config, env, optional bindings and spawnability; shared dependencies
are installed once and all installs are torn down in reverse order. Global-only
manifests receive global installs. Use a disposable spawned server for isolation.
`reuse_existing` is not supported for additional peers.

The driver is an argv list, not shell text. Exit 0 means its client assertions
passed; nonzero exit or cancellation fails the scenario. Its successful exit
never replaces the runner's YAML assertions or budget checks. It must not skip
or report success without executing the intended workflow.

The driver receives:

- `APTEVA_TEST_SERVER_URL`, `APTEVA_TEST_SERVER_API_KEY`
- `APTEVA_TEST_PROJECT_ID`, `APTEVA_TEST_INSTALL_ID`
- `APTEVA_TEST_INSTALLS`: JSON object mapping app names to exact install IDs
- `APTEVA_TEST_AGENT_IDS`: JSON array of runner-owned agents (default one)

Use `setup.agents` for multi-agent client workflows. Do not create agents inside
the driver. The runner binds its apps, captures telemetry from every agent, and
cleans up agents when the driver completes or is interrupted. Treat its owner
credential as a secret. Captured driver output is available as `driver_output`
in JSON results; the runner redacts the supplied server key.

A driver runs alongside the normal scenario interaction. Normally omit
`interaction`/`prompt` so it controls client messages itself. Runner-owned agents
start idle and receive requests through the actual app path. Existing declarative
single-prompt scenarios remain supported without a driver.

## Native frontend checks

An optional `apteva.test.yaml` extends the built-in Go commands. Each entry is an
argv command run in the app directory:

```yaml
native:
  "1":
    - [bun, test, ./ui]
  "2":
    - [bun, x, --no-install, playwright, test, --config, frontend/playwright.config.ts]
```

Only tiers 1 and 2 are accepted. Unknown keys, empty commands, and unsupported
tiers are errors. All requested checks run even when another fails, and the final
exit code stays nonzero if any check failed. `--tier all` also runs Tier 3 after
native failures and includes both in the aggregate result.

## Tier 3 timing

Preview a schedule from the CLI repository with no server, agent, app, driver
or model calls. The preview validates the timing configuration and omits the
directive, driver arguments and fixture payloads.

```sh
./apteva test --plan examples/timed-tasks.yaml
./apteva test examples/timed-tasks.yaml --plan --time realtime
```

The [Tasks example](examples/timed-tasks.yaml) schedules a real wake and
checks for duplicate completion through the observation period. To execute it
with a configured test provider, point the CLI at a local Tasks checkout.
Execution can incur model costs.

```sh
./apteva test --app-dir ../apps/mcp/tasks --json examples/timed-tasks.yaml
```

Use either `test <path> [flags]` or `test [flags] <path>`. CLI timing flags
override the YAML. Default runs use real time. `--time realtime` resets the
YAML speed to one. `--time accelerated --speed 8` divides the horizon,
timeline offsets, initial wake, named intervals and simulated operator waits
by eight. Durations use Go units or whole 24-hour days such as `30d`.
Accelerated initial wakes must fit Core's 500ms to 24h range.

```yaml
timeout: 4h35m
max_iterations: 650
simulation:
  mode: accelerated
  speed: 8
  horizon: 4h
  intervals:
    edition: 48m
    recovery: 4m
completion:
  mode: horizon
```

This yields a 30-minute observation period, six-minute editions and a
30-second recovery delay. The driver and explicitly configured local apps
receive `APTEVA_TEST_TIME_MODE`, `APTEVA_TEST_SPEED`, `APTEVA_TEST_HORIZON`,
`APTEVA_TEST_WALL_HORIZON` and effective duration strings such as
`APTEVA_TEST_INTERVAL_EDITION=6m0s`. The two horizon variables are present
when a horizon is set. Use `${APTEVA_TEST_INTERVAL_RECOVERY}` in a directive,
prompt, app config, app environment or timeline argument. Interval names are
uppercased in these variables. Drivers read them from their environment.

**The fixture must consume the intervals.** A hardcoded sleep in a driver,
an app worker schedule, a model's own `pace` request and the dates seen by
Core remain on real time. HTTP deadlines, inference, authentication,
`timeout`, `settle_for` and `finished_within` also use real time. The CLI
rejects `virtual` because participants do not share a virtual clock.

### Completion and reporting

- `assertions` is the default without a horizon. Wait for any driver and
  scheduled events, then apply the normal assertion and settling checks.
- `horizon` is implied by `simulation.horizon` or `--horizon`. Start measuring
  after the runner starts the agents, just before launching the driver.
  Wait through the horizon and for any driver to exit successfully. Evaluate
  all final assertions then. Use trajectory checks or a driver to record
  transient failures that a final snapshot would miss.
- `driver` requires `setup.driver`. Successful driver exit and delivery of
  all timeline events trigger final evaluation. YAML assertions still apply.

Use `settle_for` only with assertion completion. Allow startup time in the
wall timeout. Set `max_iterations` explicitly for long runs. The ordinary
single-project default is 10. A timeout, cancellation, or iteration limit
before the horizon fails the run. The JSON result includes `stop_reason`
and, for timed runs, `timing` with wall and scaled elapsed milliseconds,
horizon status and delivered event names. Overall `elapsed_ms` also includes
setup and teardown.

### Scheduled fixture changes

A timeline calls local fixture tools in declaration order. Entries at the
same offset run sequentially. Supply a primary app or explicit peer with
the named manifest and tool. For example, a test desk could expose a
private fixture operation for changing its audience count.

```yaml
timeline:
  - at: 48m
    event: readership_drop
    app: desk
    tool: set_readership
    args: {readers: 710}
```

Each offset is relative to the observation start. Entries must be ordered
and within the horizon. Calls use the test project ID and no agent identity.
The runner sends no agent wake. The fixture controls whether a change emits
an event. A missing sidecar, failed call or MCP error fails the scenario.
Timelines require local sidecars. Topology runs support horizons and named
intervals with runner-scoped budgets, without drivers or timelines.

### Simulated operator

A scenario driver can consult a local decision service. The driver owns the
interaction with the test app. The CLI never approves an actual transaction
or contacts an external operator.

```yaml
operator:
  start: 2026-03-27T16:30:00Z
  availability:
    timezone: Europe/Madrid
    hours: "09:00-18:00"
    weekdays: [mon, tue, wed, thu, fri]
  response_delay: 2h
  decisions:
    - match: advertising
      maximum_amount: 500
    - match: acquisition
      action: deny
```

POST JSON such as `{"id":"request-17","match":"advertising","amount":450}`
to the driver's `APTEVA_TEST_OPERATOR_URL`. The response contains `action`
and `ready_at` (a wall-clock timestamp). For `pending`, continue independent
work and repeat the same request at or after that time. The final action
is `approve` or `deny`. Polling retains the original response time. Reusing an
ID for a different request returns HTTP 409. Rule matching is exact. Unknown
requests and missing or excessive amounts on capped rules are denied. A rule
can also explicitly set `action: approve` or `action: deny`.

The operator calendar starts at the given RFC3339 instant or the real start
time. The delay elapses first, then the reply moves to the next available
opening if needed. Default availability is all day, every day in UTC. Hours
must open and close on the same local day. The calendar applies only to
operator decisions. The JSON result counts approved, denied and pending IDs.

### Usage limits

The runner checks observed token and dollar budgets during execution and
at completion. `--max-budget-usd` accumulates across scenarios and repeated
attempts. A provider can report usage after a call finishes or omit prices.
In-flight work can exceed a limit before telemetry arrives. Include token
limits even when setting a dollar limit.

`budget.scope: runner` covers the agents the CLI starts. `budget.scope:
project` adds usage from other agents in the test project, including newly
created specialists, using paginated server telemetry. Their model calls
count toward iterations. Their responses and tools cannot satisfy the
runner's assertions. The CLI stops only its own agents. Use a disposable
project for workflows that create additional agents.

Timed runs in an isolated project default to project scope. Existing
`--project-id` runs and ordinary scenarios default to runner scope. Explicit
project scope counts concurrent activity throughout that project. Results
include `usage_scope` and `usage_agent_ids`. Project scope requires server
support for the paginated telemetry history endpoint.
