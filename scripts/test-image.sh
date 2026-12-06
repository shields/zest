# Copyright © 2026 Michael Shields
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

set -eu

image=$1
broker_image='eclipse-mosquitto:2.1.4-alpine@sha256:fa12172a051310efe5bcb7a6a11b77bd5faacb82cbacd7742aa758bf024fd8e4'
dir=$(mktemp -d)
broker=''
cleanup() {
    if [ -n "$broker" ]; then docker rm -f "$broker" >/dev/null; fi
    rm -r "$dir"
}
trap cleanup EXIT
broker=$(docker run -d "$broker_image" mosquitto)
publish() {
    docker exec "$broker" mosquitto_pub -q 1 -r -t "zigbee2mqtt/$1" -m "$2"
}
for _ in $(seq 1 30); do
    if docker exec "$broker" mosquitto_pub -q 1 -t smoke/ready -m ready >/dev/null 2>&1; then break; fi
    sleep 1
done
publish bridge/state '{"state":"online"}'
publish bridge/devices '[{"friendly_name":"hall/dimmer","ieee_address":"0x01","type":"Router","power_source":"Mains (single phase)","supported":true,"interview_state":"SUCCESSFUL","definition":{"vendor":"Example","model":"DIM-1","exposes":[{"type":"numeric","property":"rampRate","access":7,"value_min":0,"value_max":127}]},"endpoints":{}}]'
publish hall/dimmer '{"rampRate":10}'
printf 'unused\n' >"$dir/password"
printf 'rules: [{match: {model: DIM-1}, settings: {rampRate: 10}}]\n' >"$dir/ok.yaml"
printf 'rules: [{match: {model: DIM-1}, settings: {rampRate: 20}}]\n' >"$dir/drift.yaml"
chmod a+rx "$dir"
chmod a+r "$dir"/*
zest() {
    docker run --rm --network "container:$broker" --read-only --cap-drop ALL -v "$dir:/config:ro" \
        -e MQTT_URL=mqtt://127.0.0.1:1883 -e MQTT_PASSWORD_FILE=/config/password "$image" "$@"
}
output=$(zest check -f /config/ok.yaml)
printf '%s\n' "$output" | grep -q 'rampRate  10       10      ok'
output=$(zest apply -yes -f /config/ok.yaml)
printf '%s\n' "$output" | grep -qx 'Nothing to change.'
status=0
zest check -f /config/drift.yaml >/dev/null || status=$?
test "$status" = 1
test "$(docker image inspect --format '{{.Config.User}}' "$image")" = '65532'
