import 'package:flutter/foundation.dart';
import 'package:http/http.dart' as http;

class ApiClient {
  static const _configuredBaseUrl = String.fromEnvironment('API_BASE_URL');
  static const _defaultBaseUrl = 'https://flashstep-api.onrender.com/api/v1';

  final Uri _baseUri;

  ApiClient({String? baseUrl})
    : _baseUri = _parseBaseUrl(
        baseUrl ??
            (_configuredBaseUrl.isEmpty ? _defaultBaseUrl : _configuredBaseUrl),
      );

  String get baseUrl => _baseUri.toString();

  factory ApiClient.withConfig() => ApiClient();

  static Uri _parseBaseUrl(String value) {
    final uri = Uri.tryParse(value.replaceFirst(RegExp(r'/+$'), ''));
    if (uri == null ||
        !uri.hasAuthority ||
        uri.host.isEmpty ||
        uri.userInfo.isNotEmpty ||
        uri.hasQuery ||
        uri.hasFragment ||
        (uri.scheme != 'https' && (kReleaseMode || uri.scheme != 'http'))) {
      throw const FormatException(
        'Invalid API base URL. Release builds require HTTPS.',
      );
    }
    return uri;
  }

  Uri uri(String path, {Map<String, String>? queryParameters}) {
    if (!path.startsWith('/') || path.startsWith('//')) {
      throw ArgumentError.value(path, 'path', 'Expected an API path');
    }
    final uri = Uri.parse('$_baseUri$path');
    return queryParameters == null
        ? uri
        : uri.replace(queryParameters: queryParameters);
  }

  Future<http.Response> request(
    String method,
    String path, {
    Map<String, String>? queryParameters,
    Map<String, String> headers = const {},
    String? body,
    http.Client? transport,
  }) async {
    final request =
        http.Request(method, uri(path, queryParameters: queryParameters))
          ..followRedirects = false
          ..headers.addAll(headers);
    if (body != null) request.body = body;
    final client = transport ?? http.Client();
    try {
      return await http.Response.fromStream(await client.send(request));
    } finally {
      if (transport == null) client.close();
    }
  }
}
