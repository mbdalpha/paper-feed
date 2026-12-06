package dev.paperfeed

import dev.paperfeed.go.tunnel.Session
import dev.paperfeed.go.tunnel.Tunnel
import java.io.IOException
import java.net.ConnectException
import java.net.SocketTimeoutException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.asExecutor
import kotlinx.coroutines.suspendCancellableCoroutine

/**
 * Catalog requests over Tailcat to the server whose pairing [code] opened the session, through
 * the Go library in `client/tunnel`. Each request is a GET of a catalog path on the server's
 * catalog port. The code stays in the session, out of every URL, header, error and log. Opening
 * checks the code, and the tunnel comes up at the first request.
 */
class TailcatHttp(code: String) : TunnelHttp {
    private val session: Session = try {
        Tunnel.open(code, UrlHttp.USER_AGENT)
    } catch (e: Exception) {
        throw failure(e)
    }

    override suspend fun get(url: String): ByteArray {
        val request = Tunnel.newRequest("/" + url.removePrefix(Catalog.TUNNEL_BASE))
        val response = suspendCancellableCoroutine { continuation ->
            continuation.invokeOnCancellation { request.cancel() }
            Dispatchers.IO.asExecutor().execute {
                continuation.resumeWith(runCatching { session.get(request) }.recoverCatching { throw failure(it) })
            }
        }
        if (response.status in 200L..299L) return response.body
        throw HttpException.of(response.status.toInt(), response.retryAfter, response.location) { response.body.decodeToString() }
    }

    override fun close() = session.close()

    private companion object {
        fun failure(e: Throwable): IOException = when (e.message) {
            Tunnel.ErrUnreachable -> ConnectException("the server is unreachable")
            Tunnel.ErrTimeout -> SocketTimeoutException("the server did not answer")
            Tunnel.ErrInvalidCode -> IOException("this is not a whole pairing code. Copy it again from the server")
            Tunnel.ErrNoPresharedKey -> IOException("this pairing code has no pre-shared key. Update Tailcat on the server")
            Tunnel.ErrTooLarge -> IOException("the reply is over ${UrlHttp.MAX_BYTES shr 20} MB")
            else -> IOException("the Tailcat connection failed")
        }
    }
}
