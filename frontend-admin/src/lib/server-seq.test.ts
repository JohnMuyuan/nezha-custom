import {
    buildServerSeqMap,
    formatRawServerIdListHint,
    formatServerIdHint,
    formatServerSeqList,
    getServerSeq,
} from "@/lib/server-seq"
import { describe, expect, it } from "vitest"

describe("server-seq helpers", () => {
    it("maps sparse server IDs to contiguous 1..N indices preserving list order", () => {
        const map = buildServerSeqMap([{ id: 1 }, { id: 4 }, { id: 7 }, { id: 37 }])
        expect(getServerSeq(map, 1)).toBe(1)
        expect(getServerSeq(map, 4)).toBe(2)
        expect(getServerSeq(map, 7)).toBe(3)
        expect(getServerSeq(map, 37)).toBe(4)
        // Falls back to raw ID when unknown
        expect(getServerSeq(map, 99)).toBe(99)
    })

    it("supports server_id items and ignores duplicates", () => {
        const map = buildServerSeqMap([
            { server_id: 10 },
            { server_id: 22 },
            { server_id: 10 },
            { server_id: 37 },
        ])
        expect(getServerSeq(map, 10)).toBe(1)
        expect(getServerSeq(map, 22)).toBe(2)
        expect(getServerSeq(map, 37)).toBe(3)
    })

    it("formats lists and hints cleanly", () => {
        const map = buildServerSeqMap([{ id: 1 }, { id: 7 }, { id: 37 }])
        expect(formatServerSeqList(map, [37, 1, 7])).toBe("1, 2, 3")
        expect(formatServerSeqList(map, [])).toBe("")
        expect(formatServerIdHint(37, 0)).toBe("数据库 ID: #37 · 排序权重: 0")
        expect(formatServerIdHint(37)).toBe("数据库 ID: #37")
        expect(formatRawServerIdListHint([37, 7])).toBe("数据库 ID: #7, #37")
        expect(formatRawServerIdListHint([])).toBeUndefined()
    })
})
