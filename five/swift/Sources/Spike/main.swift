import Foundation
import OpenAPIRuntime
import OpenAPIURLSession

/// Go writes as many digits after the second as it needs, also none.
struct AnyFraction: DateTranscoder {
    func encode(_ date: Date) throws -> String { try ISO8601DateTranscoder.iso8601WithFractionalSeconds.encode(date) }
    func decode(_ text: String) throws -> Date {
        if let date = try? ISO8601DateTranscoder.iso8601.decode(text) { return date }
        return try ISO8601DateTranscoder.iso8601WithFractionalSeconds.decode(text)
    }
}

func say(_ name: String, _ work: () async throws -> String) async {
    do { print("\(name): \(try await work())") } catch {
        print("\(name): FAILED \(String(describing: error).prefix(700).replacingOccurrences(of: "\n", with: " "))")
    }
}

let transcoders: [(String, any DateTranscoder)] = [
    ("default dates", .iso8601), ("fraction dates", .iso8601WithFractionalSeconds), ("own dates", AnyFraction()),
]
for (label, transcoder) in transcoders {
    print("-- \(label)")
    let client = Client(
        serverURL: URL(string: "http://127.0.0.1:8088")!,
        configuration: .init(dateTranscoder: transcoder),
        transport: URLSessionTransport()
    )
    func folder(_ id: String) async throws -> Components.Schemas.Folder {
        try await client.getFolder(path: .init(id: id)).ok.body.json
    }
    await say("full") {
        let f = try await folder("full")
        return "\(f.items[0].size) \(String(describing: f.items[1].note)) \(f.shared?.timeIntervalSince1970 ?? 0) \(f.birthday ?? "-")"
    }
    await say("null list") { "\(String(describing: try await folder("empty").tags))" }
    await say("404") {
        let answer = try await client.getFolder(path: .init(id: "nope"))
        let body = try answer.notFound.body.json
        return "\(body.code) \(body.values?.additionalProperties ?? [:])"
    }
    await say("409") {
        let answer = try await client.createFolder(body: .json(.init(id: "full")))
        return try answer.conflict.body.json.code
    }
    await say("201") {
        let answer = try await client.createFolder(body: .json(.init(id: "new", shared: Date(timeIntervalSince1970: 0))))
        return "\(try answer.created.body.json.shared?.timeIntervalSince1970 ?? -1)"
    }
    for id in ["whole", "nano", "newer-field", "newer-kind"] {
        await say(id) {
            let item = try await folder(id).items[0]
            return "\(item.kind) \(item.modified.timeIntervalSince1970)"
        }
    }
}
