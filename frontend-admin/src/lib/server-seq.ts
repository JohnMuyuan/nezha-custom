/**
 * 将后端按规范排序返回的服务器列表（display_index 降序、id 升序）
 * 映射为 1..N 的连续展示序号，避免删除历史服务器后出现断号。
 * 所有后端请求与选中行主键仍保持真实数据库 id。
 */
export function buildServerSeqMap(
    items?: ReadonlyArray<{ id?: number; server_id?: number }>,
): Map<number, number> {
    const map = new Map<number, number>()
    if (!items) return map
    let seq = 1
    for (const item of items) {
        const id = item.id ?? item.server_id
        if (typeof id === "number" && Number.isFinite(id) && !map.has(id)) {
            map.set(id, seq++)
        }
    }
    return map
}

/** 返回单个服务器的连续展示序号（若映射尚未就绪或目标已删除则回退真实 ID）。 */
export function getServerSeq(seqMap: ReadonlyMap<number, number>, serverId: number): number {
    return seqMap.get(serverId) ?? serverId
}

/** 供 title 悬停提示使用，方便排查问题时查看真实数据库 ID 与排序权重。 */
export function formatServerIdHint(serverId: number, displayIndex?: number): string {
    if (typeof displayIndex === "number") {
        return `数据库 ID: #${serverId} · 排序权重: ${displayIndex}`
    }
    return `数据库 ID: #${serverId}`
}

/** 将一组真实 server_id 格式化为按连续序号升序排列的字符串。 */
export function formatServerSeqList(
    seqMap: ReadonlyMap<number, number>,
    serverIds?: ReadonlyArray<number>,
): string {
    if (!serverIds || serverIds.length === 0) return ""
    const mapped = serverIds
        .filter((id) => typeof id === "number" && Number.isFinite(id))
        .map((id) => getServerSeq(seqMap, id))
    mapped.sort((a, b) => a - b)
    return mapped.join(", ")
}

/** 将一组真实 server_id 格式化为原始数据库 ID 提示文本。 */
export function formatRawServerIdListHint(serverIds?: ReadonlyArray<number>): string | undefined {
    if (!serverIds || serverIds.length === 0) return undefined
    const sorted = [...serverIds]
        .filter((id) => typeof id === "number" && Number.isFinite(id))
        .sort((a, b) => a - b)
    if (sorted.length === 0) return undefined
    return `数据库 ID: ${sorted.map((id) => `#${id}`).join(", ")}`
}
