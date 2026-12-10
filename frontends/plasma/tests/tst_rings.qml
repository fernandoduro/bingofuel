import QtQuick
import QtTest

import "../package/contents/ui"

TestCase {
    name: "Rings"
    width: 72
    height: 110
    when: windowShown

    Store {
        id: store
        groups: [{ title: "Antigravity", status: "ok", meters: [] }]
    }

    Rings {
        id: rings
        anchors.fill: parent
        store: store
        fontFamily: "DejaVu Sans"
    }

    function test_single_ring_heading_fits() {
        const heading = findChild(rings, "providerHeading")
        verify(heading)
        compare(heading.text, "Antigravity")
        verify(!heading.truncated)
    }
}
