import 'dart:convert';

import 'package:http/http.dart' as http;

import '../../../core/network/api_client.dart';
import '../../../core/network/api_endpoints.dart';
import '../../../core/network/api_errors.dart';

class AuthApiException implements Exception {
  final String message;
  final int? statusCode;
  final String? code;

  const AuthApiException(this.message, {this.statusCode, this.code});

  @override
  String toString() => message;
}

class AuthSession {
  final String token;
  final String userId;
  final String email;
  final String username;

  const AuthSession({
    required this.token,
    required this.userId,
    required this.email,
    required this.username,
  });

  factory AuthSession.fromJson(Map<String, dynamic> json) {
    final user = json['user'];
    String nestedUsername = '';
    String nestedUserId = '';
    String nestedEmail = '';

    if (user is Map<String, dynamic>) {
      nestedUsername = user['username'] as String? ?? '';
      nestedUserId = user['userId'] as String? ?? user['id'] as String? ?? '';
      nestedEmail = user['email'] as String? ?? '';
    }

    return AuthSession(
      token: json['token'] as String? ?? '',
      userId:
          json['userId'] as String? ??
          json['user_id'] as String? ??
          nestedUserId,
      email: json['email'] as String? ?? nestedEmail,
      username: json['username'] as String? ?? nestedUsername,
    );
  }
}

class AuthApi {
  final ApiClient _client;

  AuthApi(this._client);

  Map<String, String> _jsonHeaders([String? token]) {
    final headers = <String, String>{'Content-Type': 'application/json'};

    if (token != null && token.isNotEmpty) {
      headers['Authorization'] = 'Bearer $token';
    }

    return headers;
  }

  String _extractErrorMessage(
    http.Response response, {
    String fallback = 'Request failed',
  }) {
    if (response.statusCode == 401 && fallback == 'Login failed') {
      return 'Email or password is incorrect.';
    }
    return apiErrorMessage(response, fallback: fallback);
  }

  Future<AuthSession?> register({
    required String email,
    required String username,
    required String password,
  }) async {
    final response = await _client
        .request(
          'POST',
          ApiEndpoints.register,
          headers: _jsonHeaders(),
          body: jsonEncode({
            'email': email,
            'username': username,
            'password': password,
          }),
        )
        .timeout(const Duration(seconds: 30));

    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw AuthApiException(
        _extractErrorMessage(response, fallback: 'Register failed'),
        statusCode: response.statusCode,
      );
    }
    // A successful signup must remain successful if optional tour metadata is unavailable.
    try {
      final decoded = jsonDecode(response.body);
      return decoded is Map<String, dynamic>
          ? AuthSession.fromJson(decoded)
          : null;
    } catch (_) {
      return null;
    }
  }

  Future<AuthSession> login({
    required String email,
    required String password,
  }) async {
    final response = await _client
        .request(
          'POST',
          ApiEndpoints.login,
          headers: _jsonHeaders(),
          body: jsonEncode({'email': email, 'password': password}),
        )
        .timeout(const Duration(seconds: 30));

    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw AuthApiException(
        _extractErrorMessage(response, fallback: 'Login failed'),
        statusCode: response.statusCode,
      );
    }

    final decoded = jsonDecode(response.body);
    if (decoded is! Map<String, dynamic>) {
      throw Exception('Unexpected login response');
    }

    return AuthSession.fromJson(decoded);
  }

  Future<bool> validateToken(String token) async {
    final response = await _client
        .request(
          'GET',
          ApiEndpoints.me,
          headers: {'Authorization': 'Bearer $token'},
        )
        .timeout(const Duration(seconds: 30));

    return response.statusCode >= 200 && response.statusCode < 300;
  }

  Future<AuthSession> getMe(String token) async {
    final response = await _client
        .request(
          'GET',
          ApiEndpoints.me,
          headers: {'Authorization': 'Bearer $token'},
        )
        .timeout(const Duration(seconds: 30));

    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw AuthApiException(
        _extractErrorMessage(response, fallback: 'Failed to fetch user'),
        statusCode: response.statusCode,
        code: _errorCode(response),
      );
    }

    final decoded = jsonDecode(response.body);
    if (decoded is! Map<String, dynamic>) {
      throw Exception('Unexpected response format');
    }

    return AuthSession.fromJson(decoded);
  }

  String? _errorCode(http.Response response) {
    try {
      final decoded = jsonDecode(response.body);
      return decoded is Map<String, dynamic> && decoded['code'] is String
          ? decoded['code'] as String
          : null;
    } catch (_) {
      return null;
    }
  }

  Future<String?> changePassword({
    required String token,
    required String oldPassword,
    required String newPassword,
  }) async {
    final response = await _client
        .request(
          'PUT',
          ApiEndpoints.changePassword,
          headers: _jsonHeaders(token),
          body: jsonEncode({
            'old_password': oldPassword,
            'new_password': newPassword,
          }),
        )
        .timeout(const Duration(seconds: 30));

    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw AuthApiException(
        _extractErrorMessage(response, fallback: 'Password update failed'),
        statusCode: response.statusCode,
      );
    }
    // Older servers do not rotate tokens in this response.
    final decoded = jsonDecode(response.body);
    final refreshed = decoded is Map<String, dynamic> ? decoded['token'] : null;
    return refreshed is String && refreshed.isNotEmpty ? refreshed : null;
  }

  Future<void> changeUsername({
    required String token,
    required String username,
  }) async {
    final response = await _client
        .request(
          'PUT',
          ApiEndpoints.changeUsername,
          headers: _jsonHeaders(token),
          body: jsonEncode({'username': username}),
        )
        .timeout(const Duration(seconds: 30));

    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw AuthApiException(
        _extractErrorMessage(response, fallback: 'Username update failed'),
        statusCode: response.statusCode,
      );
    }
  }

  Future<void> deleteAccount({required String token}) async {
    final response = await _client
        .request(
          'DELETE',
          ApiEndpoints.deleteAccount,
          headers: _jsonHeaders(token),
        )
        .timeout(const Duration(seconds: 30));

    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw AuthApiException(
        _extractErrorMessage(response, fallback: 'Account deletion failed'),
        statusCode: response.statusCode,
      );
    }
  }
}
