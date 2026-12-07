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
broker=$(docker run -d "$broker_image" sh -c '
    mosquitto_passwd -c -b /mosquitto/config/passwords zest right &&
    chown mosquitto:mosquitto /mosquitto/config/passwords &&
    printf "listener 1883\nallow_anonymous false\npassword_file /mosquitto/config/passwords\n" \
        >/mosquitto/config/test.conf &&
    exec mosquitto -c /mosquitto/config/test.conf')
pub() {
    docker exec "$broker" mosquitto_pub -u zest -P right -q 1 "$@"
}
publish() {
    pub -r -t "zigbee2mqtt/$1" -m "$2"
}
for _ in $(seq 1 30); do
    if pub -t smoke/ready -m ready >/dev/null 2>&1; then break; fi
    sleep 1
done
publish bridge/state '{"state":"online"}'
publish bridge/devices '[{"friendly_name":"Coordinator","ieee_address":"0x00","type":"Coordinator","supported":true,"interview_state":"SUCCESSFUL","definition":null,"endpoints":{}},{"friendly_name":"hall/dimmer","ieee_address":"0x01","type":"Router","power_source":"Mains (single phase)","supported":true,"interview_state":"SUCCESSFUL","definition":{"vendor":"Example","model":"DIM-1","exposes":[{"type":"numeric","property":"rampRate","access":7,"value_min":0,"value_max":127}]},"endpoints":{}},{"friendly_name":"hall/remote","ieee_address":"0x02","type":"EndDevice","power_source":"Battery","supported":true,"interview_state":"SUCCESSFUL","definition":{"vendor":"Example","model":"REMOTE","exposes":[]},"endpoints":{"1":{"clusters":{"input":["genBasic"],"output":["genOnOff","genLevelCtrl","genScenes"]},"bindings":[{"cluster":"genOnOff","target":{"type":"endpoint","ieee_address":"0x00","endpoint":1}},{"cluster":"genOnOff","target":{"type":"group","id":1}},{"cluster":"genScenes","target":{"type":"group","id":1}}],"configured_reportings":[]}}}]'
publish bridge/groups '[{"id":1,"friendly_name":"hall/lights","description":"","scenes":[],"members":[]}]'
publish hall/dimmer '{"rampRate":10}'
printf 'right\n' >"$dir/password"
printf 'wrong\n' >"$dir/wrong"
password=password
printf 'rules: [{match: {model: DIM-1}, settings: {rampRate: 10}}]\n' >"$dir/ok.yaml"
printf 'rules: [{match: {model: DIM-1}, settings: {rampRate: 20}}]\n' >"$dir/drift.yaml"
printf 'rules: [{match: {name: hall/remote}, binds: [{endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff, genLevelCtrl]}]}]\n' >"$dir/binds.yaml"
chmod a+rx "$dir"
chmod a+r "$dir"/*
zest() {
    docker run --rm --network "container:$broker" --read-only --cap-drop ALL -v "$dir:/config:ro" \
        -e MQTT_URL=mqtt://127.0.0.1:1883 -e "MQTT_PASSWORD_FILE=/config/$password" "$image" "$@"
}
output=$(zest check -f /config/ok.yaml)
printf '%s\n' "$output" | grep -q 'rampRate  10       10      ok'
output=$(zest apply -yes -f /config/ok.yaml)
printf '%s\n' "$output" | grep -qx 'Nothing to change.'
status=0
zest check -f /config/drift.yaml >/dev/null || status=$?
test "$status" = 1
status=0
output=$(zest check -f /config/binds.yaml) || status=$?
test "$status" = 1
printf '%s\n' "$output" | grep -Eq 'bind 1 to group hall/lights +genLevelCtrl, genOnOff +genOnOff +missing'
printf '%s\n' "$output" | grep -Eq 'bind 1 to group hall/lights +- +genScenes +extra'
status=0
start=$(date +%s)
output=$(password=wrong zest check -f /config/ok.yaml 2>&1) || status=$?
test "$status" = 2
printf '%s\n' "$output" | grep -q 'server denied connect (reason: 135)'
test $(($(date +%s) - start)) -lt 10
test "$(docker image inspect --format '{{.Config.User}}' "$image")" = '65532'
