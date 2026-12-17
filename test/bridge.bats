load 'test_helper/bats-support/load'
load 'test_helper/bats-assert/load'

export xmc="$XMC_BINARY -u artemis -p artemis"

# Queue names are random so repeated runs never see each other's messages.
setup() {
    src="bridge-src-$RANDOM$RANDOM"
    dst="bridge-dst-$RANDOM$RANDOM"
}

@test "bridge relays every metadata field to the target" {
    run $xmc send "$src" "payload" -Y 7 -E 60s -d -K grp-1 --subject orders.created \
        -I id-1 -C corr-1 -R reply-q -T application/json -P env=prod
    assert_success

    run $xmc bridge "$src" --to "$xmc send $dst" -n 1
    assert_success

    run $xmc receive "$dst" -J
    assert_success
    assert_output --partial '"data":"payload"'
    assert_output --partial '"messageId":"id-1"'
    assert_output --partial '"correlationId":"corr-1"'
    assert_output --partial '"replyTo":"reply-q"'
    assert_output --partial '"contentType":"application/json"'
    assert_output --partial '"subject":"orders.created"'
    assert_output --partial '"key":"grp-1"'
    assert_output --partial '"priority":7'
    assert_output --partial '"persistent":true'
    assert_output --partial '"env":"prod"'

    # TTL is the remaining lifetime: set, and not longer than what was sent.
    [[ "$output" =~ \"ttlMs\":([0-9]+) ]]
    [ "${BASH_REMATCH[1]}" -gt 0 ]
    [ "${BASH_REMATCH[1]}" -le 60000 ]
}

@test "ndjson import keeps integer properties integral and priority 0 as 0" {
    rec='{"data":"x","priority":0,"properties":{"n":1000000}}'
    run bash -c 'printf "%s\n" "$1" | $xmc send "$2" --ndjson' _ "$rec" "$dst"
    assert_success

    run $xmc receive "$dst" -J
    assert_success
    assert_output --partial '"n":1000000'
    assert_output --partial '"priority":0'
}

@test "ndjson record without priority gets the default priority, not the lowest" {
    run bash -c 'printf "%s\n" "{\"data\":\"y\"}" | $xmc send "$1" --ndjson' _ "$dst"
    assert_success

    run $xmc receive "$dst" -J
    assert_success
    assert_output --partial '"priority":4'
}

@test "explicit send flags fill the gaps of ndjson records" {
    run bash -c 'printf "%s\n" "{\"data\":\"z\"}" | $xmc send "$1" --ndjson -Y 9 -P env=prod' _ "$dst"
    assert_success

    run $xmc receive "$dst" -J
    assert_success
    assert_output --partial '"priority":9'
    assert_output --partial '"env":"prod"'
}

@test "a target that cannot start costs no message" {
    run $xmc send "$src" "m1"
    assert_success

    run $xmc bridge "$src" --to "$XMC_BINARY -u artemis -p wrong-password send $dst" -n 1
    assert_failure
    assert_output --partial 'target command'
    refute_output --partial 'Forwarded'

    # The target failed before it confirmed anything, so the bridge never read m1.
    run $xmc receive "$src"
    assert_success
    assert_output --partial 'm1'
}

@test "bridge hands back the records the target did not confirm" {
    for m in m1 m2 m3; do
        run $xmc send "$src" "$m"
        assert_success
    done

    # Says hello, confirms the first record, then dies.
    target='sh -c '\''echo "#xmc-ack 0"; IFS= read -r l; echo "#xmc-ack 1"; exit 3'\'' _'
    run $xmc bridge "$src" --to "$target" -n 3
    assert_failure
    assert_output --partial 'exit status 3'
    assert_output --partial '"data":"m2"'
    assert_output --partial '"data":"m3"'
    refute_output --partial '"data":"m1"'
}
