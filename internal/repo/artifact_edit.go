package repo

import (
 "context"
 "crypto/sha256"
 "encoding/hex"
 "errors"
 "mime"
 "net/http"
 "os"
 "path/filepath"
 "strings"
 "time"
 "github.com/google/uuid"
 "agentflow/internal/domain"
)

var ErrArtifactEditConflict = errors.New("artifact edit conflict")
var ErrArtifactWorkspaceUnavailable = errors.New("artifact workspace unavailable")
var ErrArtifactPathUnsafe = errors.New("artifact path is outside workspace")

type ArtifactVersion struct { ID, SHA256, MediaType, Path string; Size int64; CreatedAt time.Time }

func safeArtifactPath(root, rel string) (string, error) {
 if strings.TrimSpace(root)=="" { return "", ErrArtifactWorkspaceUnavailable }
 clean:=filepath.Clean(rel); if clean=="." || filepath.IsAbs(rel) || clean==".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) { return "", ErrArtifactPathUnsafe }
 root,err:=filepath.Abs(root); if err!=nil{return "",err}; if _,err=os.Stat(root); err!=nil{return "",ErrArtifactWorkspaceUnavailable}
 target:=filepath.Join(root,clean); realRoot,err:=filepath.EvalSymlinks(root); if err!=nil{return "",err}
 parent:=filepath.Dir(target); realParent,err:=filepath.EvalSymlinks(parent); if err!=nil{return "",ErrArtifactWorkspaceUnavailable}
 realTarget:=filepath.Join(realParent,filepath.Base(target)); relRoot,err:=filepath.Rel(realRoot,realTarget); if err!=nil||relRoot==".."||strings.HasPrefix(relRoot,".."+string(os.PathSeparator)){return "",ErrArtifactPathUnsafe}
 return target,nil
}

func (r *RunsRepo) EditArtifact(ctx context.Context, runID, artifactID, base, content string) (domain.Artifact, ArtifactVersion, error) {
 var row runArtifactRow; if err:=r.DB.WithContext(ctx).Where("run_id=? AND id=?",runID,artifactID).Take(&row).Error; err!=nil{return domain.Artifact{},ArtifactVersion{},err}
 if base!="" && !strings.EqualFold(base,row.SHA256){return domain.Artifact{},ArtifactVersion{},ErrArtifactEditConflict}
 run,ok:=r.Run(runID); if !ok{return domain.Artifact{},ArtifactVersion{},ErrArtifactWorkspaceUnavailable}; target,err:=safeArtifactPath(run.WorkspaceRoot,row.Path); if err!=nil{return domain.Artifact{},ArtifactVersion{},err}
 old,err:=os.ReadFile(target); if err!=nil{return domain.Artifact{},ArtifactVersion{},ErrArtifactWorkspaceUnavailable}; h:=sha256.Sum256([]byte(content)); digest:=hex.EncodeToString(h[:]); mediaType:=mime.TypeByExtension(filepath.Ext(row.Path)); if mediaType=="" { mediaType=http.DetectContentType([]byte(content)) }; now:=time.Now().UTC(); vid:=uuid.NewString()
 tmp,err:=os.CreateTemp(filepath.Dir(target),".artifact-edit-"); if err!=nil{return domain.Artifact{},ArtifactVersion{},err}; name:=tmp.Name(); defer os.Remove(name)
 if _,err=tmp.WriteString(content); err==nil {err=tmp.Sync()}; if e:=tmp.Close();err==nil{err=e}; if err!=nil{return domain.Artifact{},ArtifactVersion{},err}; if err=os.Chmod(name, func()os.FileMode{if st,e:=os.Stat(target);e==nil{return st.Mode()};return 0644}());err!=nil{return domain.Artifact{},ArtifactVersion{},err}; if err=os.Rename(name,target);err!=nil{return domain.Artifact{},ArtifactVersion{},err}
 tx:=r.DB.WithContext(ctx).Begin(); if tx.Error!=nil{return domain.Artifact{},ArtifactVersion{},tx.Error}; hist:=runArtifactVersionRow{ID:vid,ArtifactID:artifactID,RunID:runID,SHA256:row.SHA256,SizeBytes:int64(len(old)),MediaType:row.MediaType,Path:row.Path,Content:string(old),Created:&now}; if err=tx.Create(&hist).Error;err==nil {err=tx.Model(&runArtifactRow{}).Where("run_id=? AND id=? AND sha256=?",runID,artifactID,row.SHA256).Updates(map[string]any{"content":content,"blob_id":"","sha256":digest,"size_bytes":len(content),"media_type":mediaType}).Error}; if err!=nil{tx.Rollback(); _=os.WriteFile(target,old,0644); return domain.Artifact{},ArtifactVersion{},ErrArtifactEditConflict}; if err=tx.Commit().Error;err!=nil{return domain.Artifact{},ArtifactVersion{},err}
 row.Content=content;row.SHA256=digest;row.SizeBytes=int64(len(content)); row.BlobID=""; row.MediaType=mediaType; return artifactFromRow(row,true),ArtifactVersion{ID:vid,SHA256:hist.SHA256,Size:hist.SizeBytes,MediaType:hist.MediaType,Path:hist.Path,CreatedAt:now},nil
}

func (r *RunsRepo) ArtifactVersions(ctx context.Context, runID, artifactID string) ([]ArtifactVersion,error){var rows []runArtifactVersionRow;err:=r.DB.WithContext(ctx).Where("run_id=? AND artifact_id=?",runID,artifactID).Order("created_at desc").Find(&rows).Error;out:=make([]ArtifactVersion,len(rows));for i,v:=range rows{out[i]=ArtifactVersion{ID:v.ID,SHA256:v.SHA256,Size:v.SizeBytes,MediaType:v.MediaType,Path:v.Path,CreatedAt:*v.Created}};return out,err}

func (r *RunsRepo) RestoreArtifactVersion(ctx context.Context,runID,artifactID,versionID,base string)(domain.Artifact,ArtifactVersion,error){var v runArtifactVersionRow;if err:=r.DB.WithContext(ctx).Where("run_id=? AND artifact_id=? AND id=?",runID,artifactID,versionID).Take(&v).Error;err!=nil{return domain.Artifact{},ArtifactVersion{},err};return r.EditArtifact(ctx,runID,artifactID,base,v.Content)}

