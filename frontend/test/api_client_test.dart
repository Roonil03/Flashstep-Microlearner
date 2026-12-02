import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;

import 'package:frontend/core/network/api_client.dart';

class RecordingTransport extends http.BaseClient {
  http.BaseRequest? request;
  bool closed = false;

  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    this.request = request;
    return http.StreamedResponse(Stream.value([111, 107]), 200);
  }

  @override
  void close() => closed = true;
}

void main() {
  test('default and compatibility factory honor the build configuration', () {
    const configured = String.fromEnvironment('API_BASE_URL');
    final expected =
        configured.isEmpty
            ? 'https://flashstep-api.onrender.com/api/v1'
            : configured.replaceFirst(RegExp(r'/+$'), '');
    expect(ApiClient().baseUrl, expected);
    expect(ApiClient.withConfig().baseUrl, expected);
  });

  test('explicit configuration wins and trailing slashes are normalized', () {
    final client = ApiClient(baseUrl: 'https://alternate.example/api/v1///');
    expect(client.baseUrl, 'https://alternate.example/api/v1');
    expect(client.uri('/me'), Uri.parse('https://alternate.example/api/v1/me'));
  });

  test('query values are encoded without changing the API origin', () {
    final uri = ApiClient(baseUrl: 'https://alternate.example/api/v1').uri(
      '/decks/public',
      queryParameters: {'search': 'one & two', 'cursor': 'a+b/='},
    );
    expect(uri.origin, 'https://alternate.example');
    expect(uri.path, '/api/v1/decks/public');
    expect(uri.queryParameters, {'search': 'one & two', 'cursor': 'a+b/='});
  });

  test('invalid base URLs and non-API paths are rejected', () {
    for (final value in [
      '',
      '/api/v1',
      'file:///api/v1',
      'ftp://example.com/api/v1',
      'https://name:password@example.com/api/v1',
      'https://example.com/api/v1?query=1',
      'https://example.com/api/v1#fragment',
    ]) {
      expect(() => ApiClient(baseUrl: value), throwsFormatException);
    }
    final client = ApiClient(baseUrl: 'https://alternate.example/api/v1');
    for (final path in [
      'me',
      '//other.example/me',
      'https://other.example/me',
    ]) {
      expect(() => client.uri(path), throwsArgumentError);
    }
  });

  test('debug builds support local HTTP development', () {
    expect(
      ApiClient(baseUrl: 'http://127.0.0.1:8080/api/v1').uri('/me').scheme,
      'http',
    );
  });

  test('requests preserve data and keep an injected transport open', () async {
    final transport = RecordingTransport();
    final response = await ApiClient(
      baseUrl: 'https://alternate.example/api/v1',
    ).request(
      'POST',
      '/sync/upload',
      queryParameters: {'cursor': 'a+b'},
      headers: {
        'Authorization': 'Bearer test-token',
        'Content-Type': 'application/json',
      },
      body: '{"decks":[]}',
      transport: transport,
    );
    final request = transport.request! as http.Request;
    expect(request.url.host, 'alternate.example');
    expect(request.url.queryParameters, {'cursor': 'a+b'});
    expect(request.method, 'POST');
    expect(request.headers['Authorization'], 'Bearer test-token');
    expect(request.body, '{"decks":[]}');
    expect(request.followRedirects, isFalse);
    expect(response.statusCode, 200);
    expect(response.body, 'ok');
    expect(transport.closed, isFalse);
  });

  test('redirect responses remain at the configured server', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    addTearDown(() => server.close(force: true));
    var requests = 0;
    server.listen((request) async {
      requests++;
      request.response.statusCode = HttpStatus.temporaryRedirect;
      request.response.headers.set(
        HttpHeaders.locationHeader,
        '/redirect-target',
      );
      await request.response.close();
    });
    final response = await ApiClient(
      baseUrl: 'http://127.0.0.1:${server.port}/api/v1',
    ).request('GET', '/me', headers: {'Authorization': 'Bearer test-token'});
    expect(response.statusCode, HttpStatus.temporaryRedirect);
    expect(requests, 1);
  });
}
