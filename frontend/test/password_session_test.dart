import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:frontend/core/network/api_client.dart';
import 'package:frontend/core/storage/database_manager.dart';
import 'package:frontend/core/storage/session_storage.dart';
import 'package:frontend/features/auth/data/auth_api.dart';
import 'package:frontend/features/auth/data/auth_repository.dart';

class MemorySession extends SessionStorage {
  String? token = 'original-token';
  String? userId = 'saved-user';
  int clears = 0;

  @override
  Future<String?> readToken() async => token;
  @override
  Future<String?> readUserId() async => userId;
  @override
  Future<void> saveToken(String value) async {
    token = value;
  }

  @override
  Future<void> writeUserId(String value) async {
    userId = value;
  }

  @override
  Future<void> clearAll() async {
    clears++;
    token = null;
    userId = null;
  }
}

class RecordingDatabase extends DatabaseManager {
  RecordingDatabase(SessionStorage storage) : super(storage: storage);
  int anonymousSwitches = 0;
  int deletions = 0;

  @override
  Future<void> switchToUser(String? userId) async {}
  @override
  Future<void> switchToAnonymous() async {
    anonymousSwitches++;
  }

  @override
  Future<void> deleteDatabaseForUser(String userId) async {
    deletions++;
  }
}

class PasswordApi extends AuthApi {
  PasswordApi() : super(ApiClient(baseUrl: 'https://example.invalid'));
  String? replacement = 'replacement-token';
  void Function()? beforeResponse;

  @override
  Future<String?> changePassword({
    required String token,
    required String oldPassword,
    required String newPassword,
  }) async {
    beforeResponse?.call();
    return replacement;
  }

  @override
  Future<AuthSession> getMe(String token) async {
    throw const AuthApiException(
      'Sign in again',
      statusCode: 401,
      code: 'session_revoked',
    );
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test(
    'password token rotation retains the account and its active database',
    () async {
      final storage = MemorySession();
      final database = RecordingDatabase(storage);
      final api = PasswordApi();
      final repository = AuthRepository(
        api: api,
        storage: storage,
        databaseManager: database,
      );
      await repository.changePassword(
        oldPassword: 'old-password',
        newPassword: 'new-password',
      );
      expect(storage.token, 'replacement-token');
      expect(storage.userId, 'saved-user');
      expect(storage.clears, 0);
      expect(database.anonymousSwitches, 0);
      expect(database.deletions, 0);
    },
  );

  test(
    'password response cannot overwrite a different active session',
    () async {
      final storage = MemorySession();
      final api = PasswordApi()
        ..beforeResponse = () {
          storage.token = 'different-account-token';
        };
      final repository = AuthRepository(
        api: api,
        storage: storage,
        databaseManager: RecordingDatabase(storage),
      );
      await repository.changePassword(
        oldPassword: 'old-password',
        newPassword: 'new-password',
      );
      expect(storage.token, 'different-account-token');
      expect(storage.clears, 0);
    },
  );

  test('a legacy server response keeps the existing session', () async {
    final storage = MemorySession();
    final api = PasswordApi()..replacement = null;
    final repository = AuthRepository(
      api: api,
      storage: storage,
      databaseManager: RecordingDatabase(storage),
    );
    await repository.changePassword(
      oldPassword: 'old-password',
      newPassword: 'new-password',
    );
    expect(storage.token, 'original-token');
  });

  test(
    'revoked profile refresh keeps local work available for re-authentication',
    () async {
      final storage = MemorySession();
      final encoded = base64Url.encode(
        utf8.encode(
          jsonEncode({
            'user_id': 'saved-user',
            'exp':
                DateTime.now()
                    .add(const Duration(hours: 1))
                    .millisecondsSinceEpoch ~/
                1000,
          }),
        ),
      );
      storage.token = 'header.$encoded.signature';
      final database = RecordingDatabase(storage);
      final repository = AuthRepository(
        api: PasswordApi(),
        storage: storage,
        databaseManager: database,
      );
      expect(await repository.hasValidSession(), isTrue);
      await Future<void>.delayed(Duration.zero);
      expect(storage.userId, 'saved-user');
      expect(storage.token, isNotNull);
      expect(storage.clears, 0);
      expect(database.anonymousSwitches, 0);
      expect(database.deletions, 0);
    },
  );
}
