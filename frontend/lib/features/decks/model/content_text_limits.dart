import 'dart:convert';

/// Matches the API's limits on normalized UTF-8 text, rather than characters.
abstract final class ContentTextLimits {
  static const descriptionBytes = 4096;
  static const cardTextBytes = 16384;

  static String? descriptionError(String? value, {String? previous}) =>
      _error(value, previous, descriptionBytes, 'Description');

  static String? cardError(String? value, String field, {String? previous}) =>
      _error(value, previous, cardTextBytes, field);

  static String? _error(
    String? value,
    String? previous,
    int limit,
    String field,
  ) {
    final bytes = utf8.encode((value ?? '').trim()).length;
    final previousBytes = utf8.encode(previous ?? '').length;
    if (bytes <= limit || bytes <= previousBytes) return null;
    if (previousBytes > limit) {
      return '$field cannot exceed its existing $previousBytes UTF-8 bytes. '
          'Keep or shorten this text.';
    }
    return '$field must be $limit UTF-8 bytes or less ($bytes used). '
        'Shorten this text; some characters use multiple bytes.';
  }
}
