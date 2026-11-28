import 'dart:convert';
import 'dart:io';

/// Local /v1/batch stand-in: decodes each request into NDJSON lines and
/// answers 200 (with `X-Hachi: 1`) unless [status] says otherwise.
class BatchServer {
  BatchServer._(this._server) : port = _server.port {
    _server.listen(_handle);
  }

  static Future<BatchServer> start({int port = 0}) async => BatchServer._(
      await HttpServer.bind(InternetAddress.loopbackIPv4, port));

  final HttpServer _server;

  /// Every request, as decoded lines, in arrival order.
  final requests = <List<Map<String, Object?>>>[];
  final batchIds = <String>[];
  int status = 200;

  /// Kept after [close], so a new server can take the same port.
  final int port;
  String get endpoint => 'http://127.0.0.1:$port';

  /// All lines of all requests, ctx and sdk_stats included.
  List<Map<String, Object?>> get lines => [for (final r in requests) ...r];

  /// Lines that are neither ctx nor sdk_stats.
  List<Map<String, Object?>> get records => [
        for (final l in lines)
          if (l['t'] != 'ctx' && l['t'] != 'sdk_stats') l,
      ];

  Future<void> _handle(HttpRequest req) async {
    final body = await req.fold<List<int>>([], (b, c) => b..addAll(c));
    final raw = req.headers.value('content-encoding') == 'gzip'
        ? gzip.decode(body)
        : body;
    if (status == 200) {
      requests.add([
        for (final l in utf8.decode(raw).split('\n'))
          if (l.isNotEmpty) jsonDecode(l) as Map<String, Object?>,
      ]);
      batchIds.add(req.headers.value('x-hachi-batch-id') ?? '');
    }
    req.response
      ..statusCode = status
      ..headers.set('X-Hachi', '1')
      ..headers.contentType = ContentType.json
      ..write(status == 200
          ? jsonEncode({'accepted': requests.last.length, 'rejected': []})
          : '{"error":{"code":"x","message":"x"}}');
    await req.response.close();
  }

  Future<void> close() => _server.close(force: true);
}
