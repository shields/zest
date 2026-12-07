<!--
Copyright © 2026 Michael Shields

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
-->

# Zest

Zest checks and applies Zigbee device settings declared in a file. The file
gives rules that select devices by model or friendly name and list the values
they should have: device options that Zigbee2MQTT sets through
`<device>/set`, such as a dimmer's ramp rate or a plug's power-on behavior, ZCL
attribute reporting, the members of Zigbee2MQTT groups, and bindings from a
device to a group or to another device. `zest check` compares the file with what
Zigbee2MQTT reports, and `zest apply` writes the values that differ.

## Settings file

```yaml
rules:
  - name: Dimmer ramp rate
    match:
      model: [DIM-1, DIM-2]
    settings:
      rampRate: 10
      mode: Dimmer
  - name: Hall plug
    match:
      name: hall/plug
    settings:
      power_on_behavior: "on"
    reporting:
      - endpoint: 1
        cluster: haElectricalMeasurement
        attribute: activePower
        min: 1
        max: 65000
        change: 10
```

- `match` selects devices whose model is in `model` and whose friendly name
  matches a pattern in `name`. Either field takes one string or a list, and a
  rule needs at least one of them. Patterns are Go
  [`path.Match`](https://pkg.go.dev/path#Match) globs, so `*` does not cross a
  `/`; escape a literal `[`, `]`, `*`, `?` or `\` with a backslash, and quote a
  pattern that begins with `*`. `exclude` takes name patterns to leave out.
- Rules apply in order. When two rules give the same device the same key, the
  later rule wins.
- `settings` keys are the properties Zigbee2MQTT exposes for the device. Each
  must be one the device both publishes and accepts, and its value must fit the
  device's own exposes: within a numeric range and on its step, one of an
  enum's values, or a binary's on or off value. Zest checks every device
  separately, since exposes can depend on firmware. Composite properties are
  not supported. Reserved keys are refused, with or without an endpoint suffix
  such as `_l1`.
- `reserved` lists more keys that no rule may set, such as a value that a home
  controller changes as conditions change, which a fixed value would fight. The
  keys of live state and of a single command, `brightness`, `color`,
  `color_mode`, `color_temp`, `effect`, `state` and `transition`, are always
  reserved.
- `reporting` entries are in the device's raw units, with intervals in seconds.
  The `attribute` is a ZCL attribute name, not a number. Omit `change` for a
  discrete attribute. A `max` of 65535, which turns reporting off, is refused,
  because Zigbee2MQTT then drops the entry and zest could never see it match.

A rule that matches no device is an error, which catches a typo in a model or a
pattern. Disabled and uninterviewed devices are skipped with a note when a
pattern matches them, and are an error when a rule names one exactly.

A battery-powered device sleeps, so it gets neither `settings` nor `reporting`,
which need it to answer, but it may be the source of `binds`, as a remote is.
When a pattern or model matches one, those keys of the rule are skipped for it
with a note, and the rule matches no device if nothing else is left; a rule that
names it exactly and has `settings` or `reporting` is an error.

A device that Zigbee2MQTT marks unsupported, because it generated the device's
definition from its clusters, gets its `reporting` and `binds` but not its
`settings`. Reporting and bindings need only the device's endpoint and cluster,
which the inventory lists whatever the definition. Settings are checked against
the exposes of the definition, which for a generated one need not match the
device. When a pattern or model matches such a device, the rule's settings are
skipped for it with a note; a rule that names it exactly and has settings is an
error, though a rule with only reporting or binds may name it. A rule with
neither `reporting` nor `binds` that matches only such devices matches no
device. Zigbee2MQTT gives every interviewed device a definition, but one without
a definition is treated the same, and matches no `model`.

## Groups

```yaml
groups:
  - name: kitchen/big-light/lighting-group
    members:
      - name: kitchen/big-light/luminaire
        endpoint: 11
      - name: kitchen/big-light/dimmer
        endpoint: 1
```

A `groups:` list declares which device endpoints belong to each Zigbee2MQTT
group. A file may declare only groups, with no rules.

- `name` is the group's exact friendly name. The group must already exist in
  Zigbee2MQTT: zest never creates one, and a declared group that
  `zigbee2mqtt/bridge/groups` does not list is an error.
- Each member's `name` takes one pattern or a list, with the same globs as
  `match`, and `endpoint` is 1 to 240. Zest adds each matching device's
  endpoint. Entries that name the same device and endpoint count once. A group
  may declare no members, which makes every member of it an extra.
- Zest sends `bridge/request/group/members/add` with the group's id, the
  device's IEEE address and the endpoint, and confirms the member only once
  Zigbee2MQTT republishes `bridge/groups` with it, since it answers the request
  first. Zest never removes a member or a group.
- A pattern that matches the coordinator, or a device that is disabled, not
  interviewed, battery powered or without the endpoint, skips it with a note. A
  member that names such a device exactly, or an entry that matches no device at
  all, is `blocked` instead.

Group checking is opt-in. A file with neither `groups:` nor `binds:` neither
reads `bridge/groups` nor reports any group, so a file written before groups
existed checks as before, and the broker need not let zest read that topic. A
file with either stops with an error if `bridge/groups` was never delivered.

## Bindings

```yaml
rules:
  - name: Kitchen big light dimmer
    match:
      name: kitchen/big-light/dimmer
    binds:
      - endpoint: 2
        to:
          group: kitchen/big-light/lighting-group
        clusters: [genOnOff, genLevelCtrl]
  - name: Dining table remote
    match:
      name: living-room/dining-table/rodret
    binds:
      - endpoint: 1
        to:
          device: living-room/dining-table/bulb
          endpoint: 11
        clusters: [genOnOff, genLevelCtrl]
```

A rule's `binds:` binds clusters of one endpoint of each device it selects to a
group, or to an endpoint of another device. A rule needs at least one of
`settings`, `reporting` and `binds`.

- `endpoint` is the source endpoint, 1 to 240. `to` has exactly one of `group`,
  a group's exact friendly name, and `device`, a device's exact friendly name,
  which takes `endpoint` (1 to 240, required) and refuses a pattern or an IEEE
  address. The target cannot be the coordinator, whose bindings zest leaves
  alone.
- `clusters` are ZCL cluster names, at least one and none twice. Each must be in
  the source endpoint's `input` or `output` list. Zest sends the one request
  `bridge/request/device/bind` per source endpoint and target, with the clusters
  that Zigbee2MQTT has not recorded (every declared cluster with `-resend`), and
  confirms them from the inventory it republishes.
- For a device target, Zigbee2MQTT binds a cluster only when it is an input of
  one endpoint and an output of the other, in either direction, and a cluster
  that is neither is not attempted. A cluster that fails that rule is `blocked`.
  A group target takes any cluster the source has.
- When two rules declare the same source device, source endpoint and target, the
  later rule's cluster list replaces the earlier. One rule may name each source
  endpoint and target only once.
- A target device that is absent, disabled, not interviewed or without the
  endpoint makes the bind `blocked` while a cluster still has to be written, and
  it is written once the target is back; clusters Zigbee2MQTT already records as
  bound make the row `ok`. A target group that Zigbee2MQTT does not list, a
  source without the endpoint, a cluster the source lacks, or a target that is
  the coordinator is an error, but only for a device that `-device` selects.
- Zest compares Zigbee2MQTT's record of the bindings, not the device's binding
  table, so a device that was reset in place still shows `ok` until
  `zest apply -resend` sends its bindings again. A partial binding
  is `missing`. Zigbee2MQTT answers `ok` when only some clusters bound, so zest
  counts a write as done only if every cluster it sent was bound.
- Binding a cluster makes Zigbee2MQTT set up reporting for it on the target, or
  on the members of a target group, before it answers, which can take long, so
  zest waits up to 120 s.
- A battery-powered source, such as a remote, can be written only while it is
  awake: wake it, then run `zest apply -device NAME`.
- A binding to the coordinator is never listed. Once any rule has `binds:`,
  every other binding that Zigbee2MQTT recorded on a device that is usable and
  matches `-device`, and that no rule declares, is listed as `extra`, and so is
  each cluster beyond the declared ones of a declared pair. Zest never removes a
  binding; unbind it by hand.
- `-device` selects bindings by the source device, which is the device a request
  is written to. A write that reaches another device, the target or the members
  of a target group, is held back while that device has a firmware update in
  progress or queued.

A file with `binds:` needs `bridge/groups`, to find a target group and to name
the groups of the extras, so it is an error if it never arrived.

## Commands

```sh
zest check -f settings.yaml
zest apply -f settings.yaml
```

`-f` defaults to `$ZEST_FILE`. `-device PATTERN` limits either command to
devices whose friendly name matches the pattern, with the same globs. A
malformed pattern, or one that matches none of the devices the rules select, is
an error. Every rule must still match a device in the whole inventory.

`check` subscribes to Zigbee2MQTT's retained inventory and device states and
prints every desired value beside the reported one, as `ok`, `drift`,
`missing` (the device's state has no such key, or the device is not in the
group), `unreadable` (the device has no retained state), `blocked` (zest cannot
write it, for the reason in the ACTUAL column) or `extra` (Zigbee2MQTT has it
and the file does not). It writes nothing. Reporting is compared with the
`configured_reportings` Zigbee2MQTT recorded, and group membership with
`bridge/groups`, and bindings with the `bindings` Zigbee2MQTT recorded for the
source endpoint, not read from the devices. An entry with the desired values is
still `drift` unless Zigbee2MQTT also records the cluster bound to the
coordinator on that endpoint: a device sends a report only where its binding
table points.

Zigbee2MQTT publishes a device's state retained only with the device option
`retain: true`, and zest reads the default `zigbee2mqtt` base topic only.

Both commands stop with an error unless the retained `zigbee2mqtt/bridge/state`
says `online`. Zigbee2MQTT replaces it with `offline` when it stops, and leaves
its inventory and device states behind, so a stopped one would otherwise show
stale values and ignore every write.

`apply` prints the values that differ and asks for confirmation of those it can
write, or takes `-yes`. It writes nothing to a device with a firmware update in
progress or queued, as far as the device states it can read show, and no setting
to a device with no retained state, and notes each such device. It writes one
value at a time,
`-pace` apart (2 s by default), and before each write plans again, so a value
that changed meanwhile is skipped and a device that left the inventory is
reported. A setting goes to `zigbee2mqtt/<ieee address>/set` alone, since
Zigbee2MQTT uses each converter only once per message. Zigbee2MQTT publishes the
new value only after the device acknowledges the write, which confirms it. If
the device can be read, zest then sends `/get` and compares the next state
Zigbee2MQTT publishes. Zigbee2MQTT sends no reply to a `/get`, so that state is
the device's answer or, when another frame from the device makes Zigbee2MQTT
publish first, its cache, which holds the value just written; a failed read is
only logged. A different value therefore shows that the device did not keep the
write, and the same value is reported as
`set; Zigbee2MQTT's state shows <value>`, not as confirmed. Reporting goes to
`bridge/request/device/reporting/configure` and is confirmed by the response and
by the inventory Zigbee2MQTT republishes. Zigbee2MQTT binds the cluster to the
coordinator before configuring reporting, so the same request restores a lost
binding. Zest does not remove reporting that the file stops listing.

For a file with `groups:`, every group the file does not declare, and every
member of a group that it does not declare, is listed as `extra`, apart from the
group `default_bind_group` (id 901), whose name Zigbee2MQTT forces and which
may be declared. An extra makes `check` and `apply` exit 1, and zest never
removes it; removal is a manual step. Extras of the coordinator, a disabled
device or one not interviewed are left out. With `-device`, only extra members
of matching devices are listed, since a group is none, and a `blocked` row for
an entry that matches no device is left out.

Writes go in this order, whatever the order of the rules: settings, reporting,
group members, then bindings, so that a group's members exist before a device is
bound to it.

A Zigbee2MQTT Reconfigure, a re-pair, a firmware update (after which Zigbee2MQTT
interviews and configures the device again) or a new converter version resets
reporting to the converter's defaults; `zest apply` restores it.

A device that is factory-reset, or re-paired without being removed from
Zigbee2MQTT first, loses its settings, reporting, group membership and
bindings, but Zigbee2MQTT keeps its record of the last three and the state it
last published, so they can all still show `ok`. `apply -resend -device NAME`
writes the `ok` rows of the matching devices too, since Zigbee2MQTT sends each
of these requests to the device whatever its record says, and sends a bind with
every cluster the file declares for it. Since the inventory already shows these
rows, a reporting, member or bind write counts as confirmed on Zigbee2MQTT's
answer alone. It skips a bind whose target is `blocked`. For a device that was
the target of bindings, name their source devices as well. `-resend` requires
`-device`, since a battery-powered remote answers only while awake, and the
scheduled run does not pass it. `check` does not take it.

The exit status is 0 when everything matches or every write was confirmed, 1
when something differs, a write was not confirmed or confirmation was declined,
and 2 on an error. A `blocked` or `extra` row also makes it 1. Values held back
for a firmware update leave `apply`'s status at 0, since the next run writes
them; a setting held back for want of retained state makes it 1.

A failed connection is retried for 15 s, so a client that a network policy has
not admitted yet still connects. A refusal by the broker, such as for a wrong
password, ends the wait at once, unless it is one a later attempt can overcome,
such as a busy server.

| Environment variable | Default | Purpose                                                                                  |
| -------------------- | ------- | ---------------------------------------------------------------------------------------- |
| `MQTT_URL`           | none    | MQTT 5 broker, port 1883 unless given. `tls://` is TLS 1.3 with system roots, port 8883. |
| `MQTT_USERNAME`      | `zest`  | Broker user.                                                                             |
| `MQTT_PASSWORD_FILE` | none    | File holding the broker password, with or without a newline.                             |
| `ZEST_FILE`          | none    | Settings file when `-f` is not given.                                                    |

## MQTT permissions

Zest subscribes to `zigbee2mqtt/#` and relies on the broker to deliver only
what it may read. It needs:

| Operation                        | MQTT topics                                                                                                                                                                           |
| -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Read                             | `zigbee2mqtt/bridge/state`, `zigbee2mqtt/bridge/devices`, `zigbee2mqtt/bridge/response/device/reporting/configure` and the state topics of every device, which the update guard reads |
| Write                            | `zigbee2mqtt/+/set`, `zigbee2mqtt/+/get` and `zigbee2mqtt/bridge/request/device/reporting/configure`                                                                                  |
| Read, with `groups:` or `binds:` | `zigbee2mqtt/bridge/groups`                                                                                                                                                           |
| Read, with `groups:`             | `zigbee2mqtt/bridge/response/group/members/add`                                                                                                                                       |
| Write, with `groups:`            | `zigbee2mqtt/bridge/request/group/members/add`                                                                                                                                        |
| Read, with `binds:`              | `zigbee2mqtt/bridge/response/device/bind`                                                                                                                                             |
| Write, with `binds:`             | `zigbee2mqtt/bridge/request/device/bind`                                                                                                                                              |
| Read and write                   | `zest/sync`                                                                                                                                                                           |

Deny writes to `zigbee2mqtt/bridge/set` and `zigbee2mqtt/bridge/get`, which
the `+` patterns would otherwise allow.

Grant the bind and group topics exactly, with no wildcard. Zigbee2MQTT's
pattern for its bind handler is not anchored at the end, so the handler also
runs for any topic that begins with `bridge/request/device/bind`,
`bridge/request/device/unbind` or `bridge/request/device/binds/clear`. A grant
such as `zigbee2mqtt/bridge/request/device/#` would let this account unbind
devices and clear their bindings, which zest never does.

## Development

```sh
make install
make lint test build
make test-image
```

The tests need `mosquitto` and `mosquitto_pub` on `PATH`. `make install` needs
npm, to install Prettier from the lockfile in `tools/format`, and `make lint`
needs the GitHub CLI with the actions-lock extension, which
`make actions-lock-install` installs.

The image test uses Docker. It builds a non-root Distroless image with ko and
runs `zest check` and `zest apply` in it against a disposable broker holding a
synthetic inventory. `make image` loads `ko.local/zest:latest` into the local
Docker daemon. For each revision on `main`, CI builds the multi-platform image
once, runs the image test against its amd64 variant and copies the image and its
SBOMs unchanged to `ghcr.io/shields/zest`, tagged with its
GitCalVer version, `YYYYMMDD.N`. The entry point is `zest`, so a
container's arguments are the command line, such as `apply -yes`.
