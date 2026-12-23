import org.openapitools.client.apis.DefaultApi
import org.openapitools.client.infrastructure.ClientError
import org.openapitools.client.infrastructure.ClientException
import org.openapitools.client.models.CreateFolderRequest
import java.time.Instant
import java.time.OffsetDateTime
import java.time.ZoneOffset

fun say(name: String, work: () -> Any?) = try {
    println("$name: ${work()}")
} catch (e: ClientException) {
    println("$name: ${e.statusCode} ${(e.response as? ClientError<*>)?.body}")
} catch (e: Throwable) {
    println("$name: FAILED ${e::class.simpleName} ${e.message?.take(300)?.replace("\n", " ")}")
}

fun main() {
    val api = DefaultApi("http://127.0.0.1:8088")
    say("full") { api.getFolder("full").let { "${it.items[0].propertySize} ${it.items[1].note} ${it.shared} ${it.birthday}" } }
    say("null list") { api.getFolder("empty").tags }
    say("404") { api.getFolder("nope") }
    say("409") { api.createFolder(CreateFolderRequest(id = "full")) }
    say("201") { api.createFolder(CreateFolderRequest(id = "new", shared = OffsetDateTime.ofInstant(Instant.EPOCH, ZoneOffset.UTC))).shared }
    for (id in listOf("whole", "nano", "newer-field", "newer-kind")) {
        say(id) { api.getFolder(id).items[0].let { "${it.kind} ${it.modified}" } }
    }
}
