package minidrive.objstore.domain.multipart;

import minidrive.objstore.domain.object.ETag;

/** 완료 요청에 클라이언트가 적어 보낸 파트(번호와, 업로드 때 받은 ETag). */
public record CompletedPart(PartNumber number, ETag etag) {
}
