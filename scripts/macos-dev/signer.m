// Build-host tool. Give Security.framework the identity from the private keychain directly.
// This avoids installing certificate trust just to make codesign's identity search select it.
#include <arpa/inet.h>
#import <Foundation/Foundation.h>
#import <Security/Security.h>

extern const CFStringRef kSecCodeSignerIdentity, kSecCodeSignerIdentifier, kSecCodeSignerRequirements,
                         kSecCodeSignerFlags, kSecCodeSignerRequireTimestamp, kSecCodeSignerEntitlements;
extern OSStatus SecCodeSignerCreate(CFDictionaryRef, SecCSFlags, CFTypeRef *);
extern OSStatus SecCodeSignerAddSignatureWithErrors(CFTypeRef, SecStaticCodeRef, SecCSFlags, CFErrorRef *);

static void check(OSStatus status, NSString *operation) {
    if (status == errSecSuccess) return;
    NSLog(@"%@: %@ (%d)", operation, CFBridgingRelease(SecCopyErrorMessageString(status, NULL)), (int)status);
    exit(1);
}

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        if (argc != 5) return 2;
        SecKeychainRef keychain = NULL;
        check(SecKeychainOpen(argv[1], &keychain), @"Opening signing keychain");
        NSDictionary *query = @{(__bridge id)kSecClass: (__bridge id)kSecClassIdentity,
                                (__bridge id)kSecMatchSearchList: @[(__bridge id)keychain],
                                (__bridge id)kSecReturnRef: @YES};
        CFTypeRef identity = NULL;
        check(SecItemCopyMatching((__bridge CFDictionaryRef)query, &identity), @"Finding signing identity");
        NSString *identifier = @(argv[3]);
        NSString *req = [NSString stringWithFormat:@"designated => identifier \"%@\" and certificate leaf = H\"%@\"",
                         identifier, @(argv[4])];
        NSData *entitlements = [NSPropertyListSerialization dataWithPropertyList:@{@"com.apple.security.device.audio-input": @YES}
                                       format:NSPropertyListXMLFormat_v1_0 options:0 error:NULL];
        uint32_t header[] = {htonl(0xfade7171), htonl((uint32_t)entitlements.length + 8)};
        NSMutableData *blob = [NSMutableData dataWithBytes:header length:sizeof(header)];
        [blob appendData:entitlements];
        NSDictionary *params = @{(__bridge id)kSecCodeSignerIdentity: (__bridge id)identity,
                                 (__bridge id)kSecCodeSignerIdentifier: identifier,
                                 (__bridge id)kSecCodeSignerRequirements: req,
                                 (__bridge id)kSecCodeSignerFlags: @(kSecCodeSignatureRuntime),
                                 (__bridge id)kSecCodeSignerEntitlements: blob,
                                 (__bridge id)kSecCodeSignerRequireTimestamp: @NO};
        CFTypeRef signer = NULL;
        check(SecCodeSignerCreate((__bridge CFDictionaryRef)params, 0, &signer), @"Creating signer");
        SecStaticCodeRef code = NULL;
        NSURL *url = [NSURL fileURLWithPath:@(argv[2])];
        check(SecStaticCodeCreateWithPath((__bridge CFURLRef)url, 0, &code), @"Opening code");
        CFErrorRef error = NULL;
        OSStatus status = SecCodeSignerAddSignatureWithErrors(signer, code, 0, &error);
        if (error) NSLog(@"%@", CFBridgingRelease(error));
        check(status, @"Signing");
    }
    return 0;
}
